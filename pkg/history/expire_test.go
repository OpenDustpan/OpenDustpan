package history_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/identity/identitytest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
)

const retentionSubject = "housekeeping:history-retention"

var (
	errAppend     = errors.New("append failed")
	errAuthorizer = errors.New("authorizer failed")
)

// recorder is a Redactor and a DenialLog that keep what they get.
type recorder struct {
	mu         sync.Mutex
	redactions []history.Redaction
	entries    []audit.Entry
	denied     []audit.Entry
	appendErr  error
}

// newRecorder returns a recorder whose Append fails with appendErr, when it
// is not nil.
func newRecorder(appendErr error) *recorder {
	return &recorder{mu: sync.Mutex{}, redactions: nil, entries: nil, denied: nil, appendErr: appendErr}
}

func (r *recorder) Redact(
	_ context.Context, rec history.Redaction, _ []string, e audit.Entry, _ namespace.Fence,
) (history.Redaction, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.redactions = append(r.redactions, rec)
	r.entries = append(r.entries, e)

	return rec, nil
}

func (r *recorder) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.appendErr != nil {
		return audit.Entry{}, r.appendErr
	}

	r.denied = append(r.denied, e)

	return e, nil
}

// failingAuthorizer fails with an error that is not a denial.
type failingAuthorizer struct{}

func (failingAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errAuthorizer
}

func (failingAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{}, errAuthorizer
}

func retentionPrincipal(t *testing.T) identity.Principal {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed("history-retention")
	if !ok {
		t.Fatal("no housekeeping purpose history-retention")
	}

	return principal.Housekeeping(purpose)
}

func newExpirer(t *testing.T, rec *recorder, authz identity.Authorizer) *history.Expirer {
	t.Helper()

	x, err := history.NewExpirer(history.ExpirerConfig{
		Redactor: rec, Housekeeping: retentionPrincipal(t), Authorizer: authz, Denials: rec,
		Now: func() time.Time { return time.UnixMilli(1_700_000_000_000) },
	})
	if err != nil {
		t.Fatalf("new expirer: %v", err)
	}

	return x
}

func unitObject(t *testing.T, ns namespace.Name) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("pulumi", ns, "web")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	// The object carries the stable ID of the unit of expiry(): the expiry
	// refuses a name-only object.
	return obj.WithUnitID("stk-web")
}

// expiry returns the redaction that a caller gives to Expire. It names a
// wrong actor, cause and reason on purpose: Expire must overwrite them.
func expiry(ns namespace.Name) history.Redaction {
	return history.Redaction{
		At: time.Time{}, Item: history.ItemRef{
			Unit: history.Unit{Namespace: ns, Tool: "pulumi", ID: "stk-web"},
			Kind: secret.ItemKind("plan"), Item: "plan-1",
		},
		ID: history.NewRedactionID(), By: history.Actor{Subject: "@server", TokenID: "", JobID: ""},
		Reason: "another reason", Cause: history.CauseRequest, ItemKey: "", AuditHash: "", Blobs: nil,
		KeyBlobs: nil, Targets: nil,
	}
}

func allowRedact(ns namespace.Name) *identitytest.PolicyAuthorizer {
	return identitytest.NewPolicyAuthorizer(retentionSubject, map[identity.Action][]string{
		identity.ActionUnitRedact: {identity.NamespaceObject(ns).String()},
	})
}

func TestNewExpirerNeedsItsPorts(t *testing.T) {
	t.Parallel()

	rec := newRecorder(nil)
	good := history.ExpirerConfig{
		Redactor: rec, Housekeeping: retentionPrincipal(t), Authorizer: allowRedact("acme"), Denials: rec, Now: nil,
	}

	if _, err := history.NewExpirer(good); err != nil {
		t.Fatalf("a full config = %v", err)
	}

	server := retentionPrincipal(t)
	server.Subject = "@server"

	human := retentionPrincipal(t)
	human.Kind = identity.KindPerson

	cases := map[string]func(c *history.ExpirerConfig){
		"no redactor":   func(c *history.ExpirerConfig) { c.Redactor = nil },
		"no authorizer": func(c *history.ExpirerConfig) { c.Authorizer = nil },
		"no denial log": func(c *history.ExpirerConfig) { c.Denials = nil },
		"no principal": func(c *history.ExpirerConfig) {
			c.Housekeeping.Subject, c.Housekeeping.Kind = "", ""
		},
		"the server subject": func(c *history.ExpirerConfig) { c.Housekeeping = server },
		"a person":           func(c *history.ExpirerConfig) { c.Housekeeping = human },
	}

	for name, mutate := range cases {
		cfg := good
		mutate(&cfg)

		if _, err := history.NewExpirer(cfg); !errors.Is(err, history.ErrMissingDependency) {
			t.Errorf("%s = %v, want ErrMissingDependency", name, err)
		}
	}
}

// TestRetentionIsAttributed checks that the record and the audit entry of an
// expiry name the principal of the purpose, never the server, whatever actor
// the caller put in the record.
func TestRetentionIsAttributed(t *testing.T) {
	t.Parallel()

	rec := newRecorder(nil)

	stored, err := newExpirer(t, rec, allowRedact("acme")).Expire(
		t.Context(), unitObject(t, "acme"), expiry("acme"), nil, namespace.Fence{Namespace: "acme", FailoverVersion: 1},
	)
	if err != nil {
		t.Fatalf("expire: %v", err)
	}

	if stored.By.Subject != retentionSubject || stored.Cause != history.CauseRetention ||
		stored.Reason != history.RetentionReason {
		t.Errorf("record = %+v, want the actor %s, the cause retention and its reason", stored, retentionSubject)
	}

	e := rec.entries[0]
	if e.Subject != retentionSubject || e.Subject == history.ServerSubject ||
		e.PrincipalKind != audit.PrincipalKindService || e.Action != "unit:redact" ||
		e.Outcome != audit.OutcomeSuccess || e.Validate() != nil {
		t.Errorf("entry = %+v, want the subject %s as a service", e, retentionSubject)
	}
}

// TestRetentionEntryCarriesTheChannelOfItsRun checks that the entry of an
// allowed expiry and the entry of a denied expiry take the channel of the run
// from its context, and do not name another channel.
func TestRetentionEntryCarriesTheChannelOfItsRun(t *testing.T) {
	t.Parallel()

	ctx := audit.WithChannel(t.Context(), audit.ChannelConsole)
	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}

	unit := unitObject(t, "acme")

	allowed := newRecorder(nil)
	allowing := newExpirer(t, allowed, allowRedact("acme"))

	if _, err := allowing.Expire(ctx, unit, expiry("acme"), nil, fence); err != nil {
		t.Fatalf("expire: %v", err)
	}

	denied := newRecorder(nil)
	denying := newExpirer(t, denied, identitytest.NewPolicyAuthorizer(retentionSubject, nil))

	if _, err := denying.Expire(ctx, unit, expiry("acme"), nil, fence); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("expire without the grant = %v, want a denial", err)
	}

	if len(allowed.entries) != 1 || allowed.entries[0].Channel != audit.ChannelConsole {
		t.Errorf("entries of the allowed expiry = %+v, want one with the channel %s",
			allowed.entries, audit.ChannelConsole)
	}

	if len(denied.denied) != 1 || denied.denied[0].Channel != audit.ChannelConsole {
		t.Errorf("entries of the denied expiry = %+v, want one with the channel %s",
			denied.denied, audit.ChannelConsole)
	}
}

// TestRevokeStopsRetention is the hostile table of the service layer: the
// authorizer refuses the expiry, and the expiry redacts nothing and writes one
// denied entry that names the principal.
func TestRevokeStopsRetention(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		authz identity.Authorizer
	}{
		{"no grant at all", identitytest.NewPolicyAuthorizer(retentionSubject, nil)},
		{"the action of another purpose", identitytest.NewPolicyAuthorizer(retentionSubject,
			map[identity.Action][]string{identity.ActionViewDelete: {identity.ServerObject().String()}})},
		{"the grant of another principal", identitytest.NewPolicyAuthorizer("housekeeping:saved-view-cleanup",
			map[identity.Action][]string{identity.ActionUnitRedact: {identity.ServerObject().String()}})},
		{"a grant on another namespace", allowRedact("beta")},
		{"an authorizer that fails", failingAuthorizer{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := newRecorder(nil)

			_, err := newExpirer(t, rec, tc.authz).Expire(
				t.Context(), unitObject(t, "acme"), expiry("acme"), nil,
				namespace.Fence{Namespace: "acme", FailoverVersion: 1},
			)
			if !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("expire = %v, want a denial", err)
			}

			if len(rec.redactions) != 0 || len(rec.denied) != 1 {
				t.Fatalf("redactions %d, denied entries %d; want 0 and 1", len(rec.redactions), len(rec.denied))
			}

			e := rec.denied[0]
			if e.Outcome != audit.OutcomeDenied || e.Subject != retentionSubject || e.Action != "unit:redact" ||
				e.Validate() != nil {
				t.Errorf("denied entry = %+v", e)
			}
		})
	}
}

// TestRetentionReportsAFailedDenialEntry checks that a denial entry that cannot
// be written is an error, and that nothing is redacted.
func TestRetentionReportsAFailedDenialEntry(t *testing.T) {
	t.Parallel()

	rec := newRecorder(errAppend)

	_, err := newExpirer(t, rec, identitytest.NewPolicyAuthorizer(retentionSubject, nil)).Expire(
		t.Context(), unitObject(t, "acme"), expiry("acme"), nil, namespace.Fence{Namespace: "acme", FailoverVersion: 1},
	)
	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, errAppend) || len(rec.redactions) != 0 {
		t.Fatalf("expire = %v with %d redactions; want a denial and the append error", err, len(rec.redactions))
	}
}

// TestExpireUnitRefusalReportsAFailedDenialEntry checks that a refusal of a
// unit object that is not the unit of the item, whose denial entry cannot be
// written, returns the refusal and the write error, and redacts nothing. Layer:
// the retention. Remove the returned write error of refuseUnit and this test
// fails.
func TestExpireUnitRefusalReportsAFailedDenialEntry(t *testing.T) {
	t.Parallel()

	rec := newRecorder(errAppend)
	other := unitObject(t, "acme").WithUnitID("stk-other")

	_, err := newExpirer(t, rec, allowRedact("acme")).Expire(
		t.Context(), other, expiry("acme"), nil, namespace.Fence{Namespace: "acme", FailoverVersion: 1},
	)
	if !errors.Is(err, history.ErrInvalidRedaction) || !errors.Is(err, errAppend) || len(rec.redactions) != 0 {
		t.Fatalf("expire = %v with %d redactions; want the refusal and the append error", err, len(rec.redactions))
	}
}

// TestExpireRefusesAUnitThatIsNotTheUnitOfTheItem checks that the object that
// the authorizer decides on must be the unit of the item: a grant on another
// unit cannot cover the redaction. The authorizer allows every object here.
func TestExpireRefusesAUnitThatIsNotTheUnitOfTheItem(t *testing.T) {
	t.Parallel()

	allowAll := identitytest.NewPolicyAuthorizer(retentionSubject, map[identity.Action][]string{
		identity.ActionUnitRedact: {identity.ServerObject().String()},
	})
	other, err := identity.UnitObject("pulumi", "beta", "web")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	wrongTool, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	wrongID := unitObject(t, "acme").WithUnitID("stk-other")

	// A name-only object has no stable ID. It can name another unit than the item,
	// so the expiry refuses it, also for the name of the item's own unit.
	nameOnlyOther, err := identity.UnitObject("pulumi", "acme", "other")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	nameOnlySame, err := identity.UnitObject("pulumi", "acme", "web")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	for name, obj := range map[string]identity.Object{
		"a namespace object":                 identity.NamespaceObject("acme"),
		"another namespace":                  other,
		"another tool":                       wrongTool,
		"another stable ID":                  wrongID,
		"a name-only object of another unit": nameOnlyOther,
		"a name-only object of the unit":     nameOnlySame,
		"the installation":                   identity.ServerObject(),
		"the zero object":                    {},
	} {
		rec := newRecorder(nil)

		_, err := newExpirer(t, rec, allowAll).Expire(t.Context(), obj, expiry("acme"), nil, namespace.Fence{
			Namespace: "acme", FailoverVersion: 1,
		})
		if !errors.Is(err, history.ErrInvalidRedaction) || len(rec.redactions) != 0 {
			t.Errorf("%s: expire = %v with %d redactions; want ErrInvalidRedaction and none", name, err,
				len(rec.redactions))
		}

		if len(rec.denied) != 1 || rec.denied[0].Outcome != audit.OutcomeDenied ||
			rec.denied[0].Namespace != "acme" || rec.denied[0].Validate() != nil {
			t.Errorf("%s: denied entries = %+v; want one denied entry in namespace acme", name, rec.denied)
		}
	}
}

// storedAuthorizer returns the real authorizer over a SQLite store, with the
// setting access.installationGrantsReachNamespaces set to reaches, and the
// access service that creates namespaces with their housekeeping grants.
func storedAuthorizer(t *testing.T, reaches bool) (*access.Authorizer, *access.Service, *sqlite.Store) {
	t.Helper()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: st, Callers: st, Collections: nil, Units: st, Principals: st,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	authz = authz.WithSettingsPort(access.FixedSettings(reaches))

	svc, err := access.NewService(access.ServiceConfig{
		Store: st, Directory: st, Namespaces: st, Authorizer: authz,
		Reach: access.ReachConfig{
			Grants: st, Roles: st, Callers: st, Principals: st, Collections: nil, Units: st,
			Settings: access.FixedSettings(reaches),
			Now:      nil,
		},
		Now: nil, NewID: nil, BootstrapAdmins: []string{"admin"}, Settings: access.FixedSettings(reaches),
		LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("new access service: %v", err)
	}

	return authz, svc, st
}

func createNamespace(t *testing.T, svc *access.Service, name namespace.Name) {
	t.Helper()

	admin := identity.Principal{
		Subject: "admin", DisplayName: "", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.UnixMilli(1_700_000_000_000).UTC(), Name: name,
		PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}
	e := audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "tester", IDPSubject: "", TokenID: "", Action: "namespace:create",
		Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1",
		UserAgent: "test", Channel: audit.ChannelAPI, Kind: "", Outcome: "", RequestID: "", ObjectID: "",
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}

	opts := access.CreateOptions{DefaultPlacement: false}

	if _, err := svc.CreateNamespace(t.Context(), e, admin, ns, opts); err != nil {
		t.Fatalf("create namespace %s: %v", name, err)
	}
}

// revokeGrant revokes the grant of the role on the namespace ns.
func revokeGrant(t *testing.T, svc *access.Service, st *sqlite.Store, ns namespace.Name, role string) {
	t.Helper()

	obj := identity.NamespaceObject(ns)

	list, _, err := st.ListGrantsOn(t.Context(), obj, access.GrantQuery{
		AfterSubject: "", AfterRole: "", Subject: "", Role: role, Limit: access.MaxLimit,
	})
	if err != nil || len(list) != 1 {
		t.Fatalf("grants of role %s on %s = %d, %v; want 1", role, ns, len(list), err)
	}

	admin := identity.Principal{
		Subject: "admin", DisplayName: "", Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
	e := audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "tester", IDPSubject: "", TokenID: "", Action: "grant:revoke",
		Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1",
		UserAgent: "test", Channel: audit.ChannelAPI, Kind: "", Outcome: "", RequestID: "", ObjectID: "",
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}

	if _, err = svc.Revoke(t.Context(), e, admin, obj, list[0].Grant.ID); err != nil {
		t.Fatalf("revoke %s on %s: %v", role, ns, err)
	}
}

// expireIn expires one item of the unit "web" in the namespace ns.
func expireIn(t *testing.T, x *history.Expirer, ns namespace.Name) error {
	t.Helper()

	_, err := x.Expire(t.Context(), unitObject(t, ns), expiry(ns), nil, namespace.Fence{
		Namespace: ns, FailoverVersion: 1,
	})

	return err
}

// TestRetentionReachSetting runs the expiry with the real authorizer and the
// setting access.installationGrantsReachNamespaces true and false: the stored
// grant of the principal on the namespace decides, and the revoke of that
// grant stops the expiry in the namespace in both rows.
func TestRetentionReachSetting(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		reaches bool
	}{{"the setting is true", true}, {"the setting is false", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkReachAndRevoke(t, tc.reaches)
		})
	}
}

// checkReachAndRevoke expires an item in two namespaces with the real
// authorizer, revokes the stored grant in acme, and checks that only acme is
// refused.
func checkReachAndRevoke(t *testing.T, reaches bool) {
	t.Helper()

	authz, svc, st := storedAuthorizer(t, reaches)
	createNamespace(t, svc, "acme")
	createNamespace(t, svc, "beta")

	rec := newRecorder(nil)
	x := newExpirer(t, rec, authz)

	for _, ns := range []namespace.Name{"acme", "beta"} {
		if err := expireIn(t, x, ns); err != nil {
			t.Fatalf("expire in %s: %v", ns, err)
		}
	}

	purpose, _ := principal.HousekeepingPurposeNamed("history-retention")
	revokeGrant(t, svc, st, "acme", purpose.NamespaceRole())

	if err := expireIn(t, x, "acme"); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("expire in acme after the revoke = %v, want a denial", err)
	}

	if err := expireIn(t, x, "beta"); err != nil {
		t.Fatalf("expire in beta after the revoke in acme: %v", err)
	}

	if len(rec.redactions) != 3 || len(rec.denied) != 1 {
		t.Fatalf("redactions %d, denied %d; want 3 and 1", len(rec.redactions), len(rec.denied))
	}
}
