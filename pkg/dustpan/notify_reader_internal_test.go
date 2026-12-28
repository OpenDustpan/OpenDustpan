package dustpan

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// stubPrincipals is the principal service of the reader tests.
type stubPrincipals struct {
	p   principal.Principal
	err error
}

func (s stubPrincipals) GetPrincipal(_ context.Context, _ string) (principal.Principal, error) {
	if s.err != nil {
		return principal.Principal{}, s.err
	}

	return s.p, nil
}

// stubNamespaces is the namespace getter of the reader tests.
type stubNamespaces struct {
	ns  namespace.Namespace
	err error
}

func (s stubNamespaces) Get(_ context.Context, _ namespace.Name) (namespace.Namespace, error) {
	if s.err != nil {
		return namespace.Namespace{}, s.err
	}

	return s.ns, nil
}

// stubAuthz is the authorizer of the reader tests. allow holds the triples
// "subject|action|object" that it permits.
type stubAuthz struct {
	allow map[string]bool
	err   error
}

var (
	errAuthzPort     = errors.New("the authorization store is down")
	errNamespacePort = errors.New("the namespace store is down")
	errDenialWriter  = errors.New("the audit store is down")
)

func (a stubAuthz) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if a.err != nil {
		return a.err
	}

	if a.allow[p.Subject+"|"+string(action)+"|"+obj.String()] {
		return nil
	}

	return fmt.Errorf("%w: %s may not %s on %q", identity.ErrDenied, p.Subject, action, obj.String())
}

func (a stubAuthz) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// stubDenials is the denial writer of the reader tests. It writes the entry
// that the wiring of the reader would write through the shared limiter.
type stubDenials struct {
	entries []audit.Entry
	err     error
}

func (s *stubDenials) Deny(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object, reason string,
) error {
	if s.err != nil {
		return s.err
	}

	s.entries = append(s.entries, audit.Entry{
		At: time.Time{}, Namespace: "", Subject: p.Subject, IDPSubject: "", TokenID: "",
		Action: string(action), Object: obj.String(), Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: "", UserAgent: "", Channel: "", Kind: audit.KindSecurity, Outcome: audit.OutcomeDenied,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "",
		JobID: "", Reason: reason, Origin: nil,
	})

	return nil
}

// liveShop is the namespace that holds the name shop today. The old rows
// carry another ID with the same name.
func liveShop() namespace.Namespace {
	return namespace.Namespace{
		ID: "ns-shop-2", Name: "shop", CreatedAt: time.Time{}, PrimaryInstallation: "", FailoverVersion: 0,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
}

func readerNotification(scope notify.Scope, object string) notify.Notification {
	return notify.Notification{
		ID:         "ntf-1",
		Type:       notify.JobFailed,
		Scope:      scope,
		Object:     object,
		ObjectID:   "u-1",
		Subject:    "alice",
		Agent:      "",
		Severity:   notify.SeverityWarning,
		Summary:    "The apply of network failed.",
		Links:      nil,
		Attributes: nil,
		Recipients: nil,
		DedupeKey:  "job-1/failed",
		At:         time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC),
		Sequence:   0,
	}
}

// readerCase is one row of the hostile table of the reader.
type readerCase struct {
	name       string
	id         string
	principals stubPrincipals
	namespaces stubNamespaces
	authz      stubAuthz
	denials    stubDenials
	n          notify.Notification
	want       bool
	wantErr    error
	wantActor  string
	wantReason string
}

// testPrincipal returns a principal record with every field set, so a case
// changes only what it needs.
func testPrincipal() principal.Principal {
	return principal.Principal{
		CreatedAt: time.Time{}, UpdatedAt: time.Time{}, DisabledAt: time.Time{}, ID: "", Subject: "",
		DisplayName: "", Kind: principal.Kind(""), Source: principal.Source(""), Namespace: "", GroupCount: 0,
		BreakGlass: false,
	}
}

func readerCases() []readerCase {
	shop := notify.NewNamespaceScope("ns-shop-2", "shop")
	now := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	ns := liveShop()

	alice := testPrincipal()
	alice.ID, alice.Subject, alice.DisplayName, alice.Kind, alice.Namespace =
		"prn-alice", "alice", "Alice", principal.KindPerson, "shop"

	disabled := alice
	disabled.DisabledAt = now

	return []readerCase{
		{
			name:       "an unknown principal",
			id:         "prn-gone",
			principals: stubPrincipals{p: testPrincipal(), err: principal.ErrNotFound},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz:      stubAuthz{allow: nil, err: nil},
			denials:    stubDenials{entries: nil, err: nil},
			n:          readerNotification(shop, "opentofu:shop/network"),
			want:       false, wantErr: nil, wantActor: "prn-gone", wantReason: reasonUnknownPrincipal,
		},
		{
			name:       "a disabled principal",
			id:         "",
			principals: stubPrincipals{p: disabled, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz:      stubAuthz{allow: nil, err: nil},
			denials:    stubDenials{entries: nil, err: nil},
			n:          readerNotification(shop, "opentofu:shop/network"),
			want:       false, wantErr: nil, wantActor: "alice", wantReason: reasonDisabledPrincipal,
		},
		{
			name:       "an authorizer error",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz:      stubAuthz{allow: nil, err: errAuthzPort},
			denials:    stubDenials{entries: nil, err: nil},
			n:          readerNotification(shop, "opentofu:shop/network"),
			want:       false, wantErr: errAuthzPort, wantActor: "alice", wantReason: reasonAuthorizer,
		},
		{
			name:       "a namespace getter error",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: noNamespace(), err: errNamespacePort},
			authz:      stubAuthz{allow: map[string]bool{"alice|namespace:read|shop": true}, err: nil},
			denials:    stubDenials{entries: nil, err: nil},
			n:          readerNotification(shop, "opentofu:shop/network"),
			want:       false, wantErr: errNamespacePort, wantActor: "alice", wantReason: reasonNamespacePort,
		},
		{
			name:       "a denial writer error",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz:      stubAuthz{allow: nil, err: nil},
			denials:    stubDenials{entries: nil, err: errDenialWriter},
			n:          readerNotification(shop, "opentofu:shop/network"),
			want:       false, wantErr: errDenialWriter, wantActor: "", wantReason: "",
		},
		{
			name:       "a namespace that is gone",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: noNamespace(), err: namespace.ErrNotFound},
			authz:      stubAuthz{allow: map[string]bool{"alice|namespace:read|shop": true}, err: nil},
			denials:    stubDenials{entries: nil, err: nil},
			n:          readerNotification(shop, "opentofu:shop/network"),
			want:       false, wantErr: nil, wantActor: "alice", wantReason: reasonNamespaceGone,
		},
		{
			name:       "a scope ID of an old namespace",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz:      stubAuthz{allow: map[string]bool{"alice|namespace:read|shop": true}, err: nil},
			denials:    stubDenials{entries: nil, err: nil},
			n:          readerNotification(notify.NewNamespaceScope("ns-shop-1", "shop"), "notifications:shop"),
			want:       false, wantErr: nil, wantActor: "alice", wantReason: reasonScopeIDMismatch,
		},
		{
			name:       "the server scope without server:observe",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz:      stubAuthz{allow: nil, err: nil},
			denials:    stubDenials{entries: nil, err: nil},
			n:          readerNotification(notify.ServerScope(), "notifications:@server"),
			want:       false, wantErr: nil, wantActor: "alice", wantReason: reasonNoGrant,
		},
		{
			// The principal reads the namespace but holds no grant for the
			// read of the unit: only the unit check refuses it.
			name:       "a unit with namespace read and no unit read",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz: stubAuthz{
				allow: map[string]bool{"alice|namespace:read|shop": true},
				err:   nil,
			},
			denials: stubDenials{entries: nil, err: nil},
			n:       readerNotification(shop, "opentofu:shop/network"),
			want:    false, wantErr: nil, wantActor: "alice", wantReason: reasonNoGrant,
		},
		{
			name:       "a unit of another collection",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz: stubAuthz{
				allow: map[string]bool{"alice|namespace:read|shop": true},
				err:   nil,
			},
			denials: stubDenials{entries: nil, err: nil},
			n:       readerNotification(shop, "opentofu:other/network"),
			want:    false, wantErr: nil, wantActor: "alice", wantReason: reasonUnitScope,
		},
		{
			// The principal reads the namespace only: the collection check refuses.
			name:       "a collection with namespace read and no collection read",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz:      stubAuthz{allow: map[string]bool{"alice|namespace:read|shop": true}, err: nil},
			denials:    stubDenials{entries: nil, err: nil},
			n:          lockNotification(shop, "shop/payments"),
			want:       false, wantErr: nil, wantActor: "alice", wantReason: reasonNoGrant,
		},
		{
			name:       "a collection of another namespace",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz: stubAuthz{
				allow: map[string]bool{"alice|namespace:read|shop": true, "alice|collection:read|other/payments": true},
				err:   nil,
			},
			denials: stubDenials{entries: nil, err: nil},
			n:       lockNotification(shop, "other/payments"),
			want:    false, wantErr: nil, wantActor: "alice", wantReason: reasonCollectionScope,
		},
		{
			name:       "a lock on an object that does not parse",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz:      stubAuthz{allow: map[string]bool{"alice|namespace:read|shop": true}, err: nil},
			denials:    stubDenials{entries: nil, err: nil},
			n:          lockNotification(shop, "shop/pay\nments"),
			want:       false, wantErr: nil, wantActor: "alice", wantReason: reasonLockObject,
		},
		{
			name:       "a collection with no ID",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz: stubAuthz{
				allow: map[string]bool{"alice|namespace:read|shop": true, "alice|collection:read|shop/payments": true},
				err:   nil,
			},
			denials: stubDenials{entries: nil, err: nil},
			n:       withoutObjectID(lockNotification(shop, "shop/payments")),
			want:    false, wantErr: nil, wantActor: "alice", wantReason: reasonCollectionNoID,
		},
		{
			name:       "a collection that the principal can read",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz: stubAuthz{
				allow: map[string]bool{"alice|namespace:read|shop": true, "alice|collection:read|shop/payments": true},
				err:   nil,
			},
			denials: stubDenials{entries: nil, err: nil},
			n:       lockNotification(shop, "shop/payments"),
			want:    true, wantErr: nil, wantActor: "", wantReason: "",
		},
		{
			name:       "a unit notification that the principal can read",
			id:         "",
			principals: stubPrincipals{p: alice, err: nil},
			namespaces: stubNamespaces{ns: ns, err: nil},
			authz: stubAuthz{
				allow: map[string]bool{
					"alice|namespace:read|shop":             true,
					"alice|unit:read|opentofu:shop/network": true,
					"alice|job:read|opentofu:shop/network":  true,
				},
				err: nil,
			},
			denials: stubDenials{entries: nil, err: nil},
			n:       readerNotification(shop, "opentofu:shop/network"),
			want:    true, wantErr: nil, wantActor: "", wantReason: "",
		},
	}
}

// lockNotification returns the notification of a lock on object.
func lockNotification(scope notify.Scope, object string) notify.Notification {
	n := readerNotification(scope, object)
	n.Type = notify.LockHeldTooLong

	return n
}

// withoutObjectID returns n with no stable ID of its object.
func withoutObjectID(n notify.Notification) notify.Notification {
	n.ObjectID = ""

	return n
}

// canReadID returns the principal ID that a case passes to CanRead.
func canReadID(tc *readerCase) string {
	if tc.id == "" {
		return "prn-alice"
	}

	return tc.id
}

// newCaseReader builds the reader of one case with its own denial writer.
func newCaseReader(tc *readerCase, denials *stubDenials) *notifyReader {
	denials.err = tc.denials.err

	return &notifyReader{
		units:      nil,
		principals: tc.principals, namespaces: tc.namespaces, authz: tc.authz, denials: denials,
	}
}

// wantEntriesOf returns the number of denial entries of a case. A writer
// error stops the entry before it is written.
func wantEntriesOf(tc *readerCase) int {
	if tc.want || tc.denials.err != nil {
		return 0
	}

	return 1
}

// TestNewNotifyReaderRefusesNil is the removal test of the required ports of
// the constructor: each nil argument gives an error. Remove the nil check of
// the denial writer, and this test fails: "newNotifyReader(..., nil) = <a
// reader> (<nil>), want nil and an error". A reader that records nothing
// would let a refusal pass unseen.
func TestNewNotifyReaderRefusesNil(t *testing.T) {
	t.Parallel()

	svc := &principal.Service{}
	namespaces := stubNamespaces{ns: liveShop(), err: nil}
	authz := stubAuthz{allow: nil, err: nil}
	var denials stubDenials

	tests := []struct {
		name  string
		build func() (*notifyReader, error)
	}{
		{
			"a nil principal service",
			func() (*notifyReader, error) { return newNotifyReader(nil, namespaces, authz, &denials) },
		},
		{
			"a nil namespace getter",
			func() (*notifyReader, error) { return newNotifyReader(svc, nil, authz, &denials) },
		},
		{
			"a nil authorizer",
			func() (*notifyReader, error) { return newNotifyReader(svc, namespaces, nil, &denials) },
		},
		{
			"a nil denial writer",
			func() (*notifyReader, error) { return newNotifyReader(svc, namespaces, authz, nil) },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r, err := tc.build()
			if err == nil || r != nil {
				t.Fatalf("newNotifyReader = %v (%v), want nil and an error", r, err)
			}
		})
	}

	r, err := newNotifyReader(svc, namespaces, authz, &denials)
	if err != nil || r == nil {
		t.Fatalf("newNotifyReader with four ports = %v (%v), want a reader", r, err)
	}
}

// TestCanReadHostile is the table of hostile cases of the reader: each row
// reaches only the reader, as if every other layer had failed. Each refusal
// writes one denial entry, and the authorizer error writes one too.
func TestCanReadHostile(t *testing.T) {
	t.Parallel()

	cases := readerCases()
	for i := range cases {
		t.Run(cases[i].name, func(t *testing.T) {
			t.Parallel()
			runHostileCase(t, &cases[i])
		})
	}
}

// runHostileCase runs one row of the hostile table.
func runHostileCase(t *testing.T, tc *readerCase) {
	t.Helper()

	var denials stubDenials
	r := newCaseReader(tc, &denials)

	got, err := r.CanRead(t.Context(), canReadID(tc), tc.n)
	if got != tc.want || !errors.Is(err, tc.wantErr) {
		t.Fatalf("CanRead = %t (%v), want %t (%v)", got, err, tc.want, tc.wantErr)
	}

	if len(denials.entries) != wantEntriesOf(tc) {
		t.Fatalf("denial entries = %d, want %d", len(denials.entries), wantEntriesOf(tc))
	}

	if tc.want || tc.denials.err != nil {
		return
	}

	e := denials.entries[0]
	if e.Subject != tc.wantActor || e.Reason != tc.wantReason ||
		e.Kind != audit.KindSecurity || e.Outcome != audit.OutcomeDenied {
		t.Fatalf("denial entry = %+v, want actor %q and reason %q", e, tc.wantActor, tc.wantReason)
	}
}

// TestCanReadUnitReadDenialAction checks that the refusal of a principal that
// reads the namespace but holds no grant for the unit writes exactly one
// denial entry, and that the action of the entry is unit:read. Replace the
// unit read check with error(nil) and this test fails: no entry is written.
func TestCanReadUnitReadDenialAction(t *testing.T) {
	t.Parallel()

	cases := readerCases()

	for i := range cases {
		if cases[i].name != "a unit with namespace read and no unit read" {
			continue
		}

		var denials stubDenials
		r := newCaseReader(&cases[i], &denials)

		got, err := r.CanRead(t.Context(), canReadID(&cases[i]), cases[i].n)
		if got || err != nil {
			t.Fatalf("CanRead = %t (%v), want false and no error", got, err)
		}

		if len(denials.entries) != 1 || denials.entries[0].Action != string(identity.ActionUnitRead) {
			t.Fatalf("denial entries = %+v, want one entry with the action %s",
				denials.entries, identity.ActionUnitRead)
		}

		return
	}

	t.Fatal("the row of the unit read check is missing from the table")
}

// TestCanReadServiceTokenWarning checks that a principal reads a warning about
// a service token only with the permission to list the tokens, and that the
// denial names that permission.
func TestCanReadServiceTokenWarning(t *testing.T) {
	t.Parallel()

	const (
		read   = "alice|namespace:read|shop"
		tokens = "alice|namespace:manage-principal-tokens|shop"
	)

	alice := testPrincipal()
	alice.ID, alice.Subject, alice.Kind = "prn-alice", "alice", principal.KindPerson

	n := readerNotification(notify.NewNamespaceScope("ns-shop-2", "shop"), "shop")
	n.Type, n.ObjectID = notify.ServiceTokenExpiryWarning, "ns-shop-2"

	for name, tc := range map[string]struct {
		allow  map[string]bool
		want   bool
		denied string
	}{
		"both permissions": {map[string]bool{read: true, tokens: true}, true, ""},
		"read only":        {map[string]bool{read: true}, false, "namespace:manage-principal-tokens"},
		"tokens only":      {map[string]bool{tokens: true}, false, "namespace:read"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var denials stubDenials

			r := newCaseReader(&readerCase{
				name: name, id: "", principals: stubPrincipals{p: alice, err: nil},
				namespaces: stubNamespaces{ns: liveShop(), err: nil}, authz: stubAuthz{allow: tc.allow, err: nil},
				denials: stubDenials{entries: nil, err: nil}, n: n, want: tc.want, wantErr: nil, wantActor: "",
				wantReason: "",
			}, &denials)

			got, err := r.CanRead(t.Context(), "prn-alice", n)
			if got != tc.want || err != nil {
				t.Fatalf("CanRead = %t (%v), want %t", got, err, tc.want)
			}

			if !tc.want && (len(denials.entries) != 1 || denials.entries[0].Action != tc.denied) {
				t.Fatalf("denial entries = %+v, want one with the action %s", denials.entries, tc.denied)
			}
		})
	}
}

// TestCanReadDenialEntry is the denial-entry test of the reader: each row of
// the hostile table that refuses writes one audit entry, with the actor and
// the reason. Remove a deny call and this test fails on that row.
func TestCanReadDenialEntry(t *testing.T) {
	t.Parallel()

	cases := readerCases()
	for i := range cases {
		if cases[i].want || cases[i].denials.err != nil {
			continue
		}

		t.Run(cases[i].name, func(t *testing.T) {
			t.Parallel()

			var denials stubDenials
			r := newCaseReader(&cases[i], &denials)

			if _, err := r.CanRead(t.Context(), canReadID(&cases[i]), cases[i].n); !errors.Is(err, cases[i].wantErr) {
				t.Fatalf("CanRead = %v, want %v", err, cases[i].wantErr)
			}

			if len(denials.entries) != 1 {
				t.Fatalf("denial entries = %d, want 1", len(denials.entries))
			}

			e := denials.entries[0]
			if e.Subject != cases[i].wantActor || e.Reason != cases[i].wantReason ||
				e.Action == "" || e.Object == "" {
				t.Fatalf("denial entry = %+v, want the actor, the reason, the action and the object", e)
			}
		})
	}
}

// TestCanReadUsesTheScopeID is the removal test of the guard that compares
// the ID of a notification scope with the ID of the live namespace. A
// principal of the namespace made again with the name of the old ID cannot
// read a notification with the old ID and the live name. Remove the ID
// comparison in liveNamespace, and this test fails: "CanRead = true (nil),
// want false (nil)".
func TestCanReadUsesTheScopeID(t *testing.T) {
	t.Parallel()

	old := notify.NewNamespaceScope("ns-shop-1", "shop")
	ns := liveShop()
	n := readerNotification(old, "notifications:shop")

	alice := testPrincipal()
	alice.ID, alice.Subject, alice.DisplayName, alice.Kind, alice.Namespace =
		"prn-alice", "alice", "Alice", principal.KindPerson, "shop"

	tc := readerCase{
		name:       "a scope ID of an old namespace",
		id:         "",
		principals: stubPrincipals{p: alice, err: nil},
		namespaces: stubNamespaces{ns: ns, err: nil},
		authz: stubAuthz{
			allow: map[string]bool{
				"alice|namespace:read|shop":                 true,
				"alice|namespace:manage-notifications|shop": true,
			},
			err: nil,
		},
		denials:    stubDenials{entries: nil, err: nil},
		n:          n,
		want:       false,
		wantErr:    nil,
		wantActor:  "alice",
		wantReason: reasonScopeIDMismatch,
	}

	var denials stubDenials
	r := newCaseReader(&tc, &denials)

	got, err := r.CanRead(t.Context(), alice.ID, n)
	if err != nil || got {
		t.Fatalf("CanRead = %t (%v), want false (nil)", got, err)
	}

	if len(denials.entries) != 1 || denials.entries[0].Reason != reasonScopeIDMismatch {
		t.Fatalf("denial entries = %+v, want one entry with the reason %q", denials.entries, reasonScopeIDMismatch)
	}
}

// reusedNameAuthz follows a grant by the stable ID of the unit, as the
// authorizer does: it fills in an ID only when the object has none, and the
// name of the event then gives the unit that has the name now.
type reusedNameAuthz struct{ stubAuthz }

func (a reusedNameAuthz) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if action != identity.ActionUnitRead && action != identity.ActionJobRead {
		return a.stubAuthz.Authorize(ctx, p, action, obj)
	}

	if obj.UnitID() == "" {
		obj = obj.WithUnitID("ws-new")
	}

	if obj.UnitID() == "ws-new" {
		return nil
	}

	return fmt.Errorf("%w: no grant on the unit %s", identity.ErrDenied, obj.UnitID())
}

// TestCanReadFollowsTheUnitOfTheEvent proves that a grant on a unit that got
// the name of an older unit does not open the notifications of the older one,
// and that a notification of a unit with no stable ID is refused.
func TestCanReadFollowsTheUnitOfTheEvent(t *testing.T) {
	t.Parallel()

	alice := testPrincipal()
	alice.ID, alice.Subject, alice.Kind, alice.Namespace = "prn-alice", "alice", principal.KindPerson, "shop"

	for unitID, want := range map[string]struct {
		ok     bool
		reason string
	}{
		"ws-new": {ok: true, reason: ""},
		"ws-old": {ok: false, reason: reasonNoGrant},
		"":       {ok: false, reason: reasonUnitNoID},
	} {
		t.Run("unit "+unitID, func(t *testing.T) {
			t.Parallel()

			denials := &stubDenials{entries: nil, err: nil}
			r := &notifyReader{
				units:      nil,
				principals: stubPrincipals{p: alice, err: nil}, namespaces: stubNamespaces{ns: liveShop(), err: nil},
				authz: reusedNameAuthz{stubAuthz{
					allow: map[string]bool{"alice|namespace:read|shop": true}, err: nil,
				}},
				denials: denials,
			}
			n := readerNotification(notify.NewNamespaceScope("ns-shop-2", "shop"), "opentofu:shop/network")
			n.ObjectID = unitID

			ok, err := r.CanRead(t.Context(), "prn-alice", n)
			if err != nil || ok != want.ok {
				t.Fatalf("CanRead = %v, %v, want %v", ok, err, want.ok)
			}

			if want.reason != "" && (len(denials.entries) != 1 || denials.entries[0].Reason != want.reason) {
				t.Fatalf("denial entries = %+v, want one with the reason %q", denials.entries, want.reason)
			}
		})
	}
}

// TestCanReadJobNotification proves that the notification of a job needs
// job:read on its unit in addition to unit:read, that a notification of the
// unit itself does not, and that a job with no unit is refused. The refusal
// names the action that the principal lacks.
func TestCanReadJobNotification(t *testing.T) {
	t.Parallel()

	const network = "opentofu:shop/network"

	alice := testPrincipal()
	alice.ID, alice.Subject, alice.Kind, alice.Namespace = "prn-alice", "alice", principal.KindPerson, "shop"

	for name, tc := range map[string]struct {
		kind    notify.Type
		object  string
		actions []identity.Action
		want    bool
		denied  identity.Action
	}{
		"a job, with both actions": {
			notify.JobFailed, network, []identity.Action{identity.ActionUnitRead, identity.ActionJobRead}, true, "",
		},
		"a job, with unit:read only": {
			notify.JobAwaitingApproval, network, []identity.Action{identity.ActionUnitRead}, false, identity.ActionJobRead,
		},
		"a job, with job:read only": {
			notify.JobFailed, network, []identity.Action{identity.ActionJobRead}, false, identity.ActionUnitRead,
		},
		"a job of a later version, with unit:read only": {
			"job.paused", network, []identity.Action{identity.ActionUnitRead}, false, identity.ActionJobRead,
		},
		"the unit, with unit:read only": {
			notify.LockHeldTooLong, network, []identity.Action{identity.ActionUnitRead}, true, "",
		},
		"a job with no unit": {
			notify.JobFailed, "shop", []identity.Action{identity.ActionUnitRead, identity.ActionJobRead}, false, identity.ActionJobRead,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			allow := map[string]bool{"alice|namespace:read|shop": true}
			for _, action := range tc.actions {
				allow["alice|"+string(action)+"|"+tc.object] = true
			}

			denials := &stubDenials{entries: nil, err: nil}
			r := &notifyReader{
				units:      nil,
				principals: stubPrincipals{p: alice, err: nil}, namespaces: stubNamespaces{ns: liveShop(), err: nil},
				authz: stubAuthz{allow: allow, err: nil}, denials: denials,
			}

			n := readerNotification(notify.NewNamespaceScope("ns-shop-2", "shop"), tc.object)
			n.Type = tc.kind

			got, err := r.CanRead(t.Context(), alice.ID, n)
			if got != tc.want || err != nil {
				t.Fatalf("CanRead = %t, %v, want %t", got, err, tc.want)
			}

			if tc.want {
				return
			}

			if len(denials.entries) != 1 || denials.entries[0].Action != string(tc.denied) {
				t.Fatalf("denial entries = %+v, want one with the action %s", denials.entries, tc.denied)
			}
		})
	}
}

// jobReadAuthz allows each action except job:read. It allows job:read only on
// the unit with the stable ID unitID, and it returns err for it when err is
// set.
type jobReadAuthz struct {
	stubAuthz

	unitID string
	err    error
}

func (a jobReadAuthz) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, obj identity.Object,
) error {
	switch {
	case action != identity.ActionJobRead:
		return nil
	case a.err != nil:
		return a.err
	case obj.UnitID() == a.unitID:
		return nil
	default:
		return fmt.Errorf("%w: no grant on the unit %q", identity.ErrDenied, obj.UnitID())
	}
}

// TestCanReadJobReadCheck reaches only the check of job:read, because each other
// action is allowed. The check follows the stable ID of the unit, so a grant on
// a new unit with the same name does not open the jobs of the old one. An
// authorizer that cannot decide gives no access.
func TestCanReadJobReadCheck(t *testing.T) {
	t.Parallel()

	alice := testPrincipal()
	alice.ID, alice.Subject, alice.Kind, alice.Namespace = "prn-alice", "alice", principal.KindPerson, "shop"

	noStub := stubAuthz{allow: nil, err: nil}

	for name, tc := range map[string]struct {
		authz  jobReadAuthz
		want   bool
		err    error
		reason string
	}{
		"a grant on the unit of the event": {jobReadAuthz{noStub, "u-1", nil}, true, nil, ""},
		"a grant on a new unit with the name": {
			jobReadAuthz{noStub, "u-2", nil}, false, nil, reasonNoGrant,
		},
		"an authorizer that cannot decide": {
			jobReadAuthz{noStub, "u-1", errAuthzPort}, false, errAuthzPort, reasonAuthorizer,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			denials := &stubDenials{entries: nil, err: nil}
			r := &notifyReader{
				units:      nil,
				principals: stubPrincipals{p: alice, err: nil}, namespaces: stubNamespaces{ns: liveShop(), err: nil},
				authz: tc.authz, denials: denials,
			}

			got, err := r.CanRead(t.Context(), alice.ID,
				readerNotification(notify.NewNamespaceScope("ns-shop-2", "shop"), "opentofu:shop/network"))
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("CanRead = %t, %v, want %t, %v", got, err, tc.want, tc.err)
			}

			if tc.reason == "" {
				return
			}

			if len(denials.entries) != 1 || denials.entries[0].Reason != tc.reason ||
				denials.entries[0].Action != string(identity.ActionJobRead) {
				t.Fatalf("denial entries = %+v, want one for %s with the reason %q",
					denials.entries, identity.ActionJobRead, tc.reason)
			}
		})
	}
}

// TestScopeRefusalAsksForBothScopeActions proves, with the real reader, that
// the creator of a subscription needs the read action and the action to manage
// notifications on the scope, and no action on a unit. The refusal names the
// action that is missing.
func TestScopeRefusalAsksForBothScopeActions(t *testing.T) {
	t.Parallel()

	alice := testPrincipal()
	alice.ID, alice.Subject, alice.Kind = "prn-alice", "alice", principal.KindPerson

	const (
		read, manage          = "alice|namespace:read|shop", "alice|namespace:manage-notifications|shop"
		observe, manageServer = "alice|server:observe|@server", "alice|server:manage-notifications|@server"
	)

	shop, server := notify.NewNamespaceScope("ns-shop-2", "shop"), notify.ServerScope()

	for name, tc := range map[string]struct {
		scope  notify.Scope
		allow  map[string]bool
		denied string
	}{
		"both actions on a namespace": {shop, map[string]bool{read: true, manage: true}, ""},
		"no manage on a namespace":    {shop, map[string]bool{read: true}, notify.ActionManage},
		"no read on a namespace":      {shop, map[string]bool{manage: true}, notify.ActionRead},
		"both actions on the server":  {server, map[string]bool{observe: true, manageServer: true}, ""},
		"no manage on the server":     {server, map[string]bool{observe: true}, notify.ActionManageServer},
		"no observe on the server":    {server, map[string]bool{manageServer: true}, notify.ActionObserve},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			denials := &stubDenials{entries: nil, err: nil}
			r := &notifyReader{
				units:      nil,
				principals: stubPrincipals{p: alice, err: nil}, namespaces: stubNamespaces{ns: liveShop(), err: nil},
				authz: stubAuthz{allow: tc.allow, err: nil}, denials: denials,
			}

			want := ""
			if tc.denied != "" {
				want = notify.ReasonCreatorAccess
			}

			got, err := r.ScopeRefusal(t.Context(), alice.ID, tc.scope)
			if err != nil || got != want {
				t.Fatalf("ScopeRefusal = %q, %v (denials %+v), want %q", got, err, denials.entries, want)
			}

			if tc.denied != "" && (len(denials.entries) != 1 || denials.entries[0].Action != tc.denied) {
				t.Fatalf("denial entries = %+v, want one for %s", denials.entries, tc.denied)
			}
		})
	}
}

// TestReaderNamesTheAllowlist proves that a refusal of an IP allowlist is a
// refusal as before, and that the answer and the denial entry name the
// allowlist and not a missing grant.
func TestReaderNamesTheAllowlist(t *testing.T) {
	t.Parallel()

	alice := testPrincipal()
	alice.ID, alice.Subject, alice.Kind = "prn-alice", "alice", principal.KindPerson

	// The real gate: its error also matches identity.ErrDenied, so the reader must
	// look for the allowlist first.
	gate, err := ipallow.NewGate(
		allowAllAuthorizer{},
		listedRules{Rules: nil},
		func(context.Context) (bool, error) { return true, nil },
		nil,
	)
	if err != nil {
		t.Fatalf("ipallow.NewGate: %v", err)
	}

	shop := notify.NewNamespaceScope("ns-shop-2", "shop")
	denials := &stubDenials{entries: nil, err: nil}
	r := &notifyReader{
		units:      nil,
		principals: stubPrincipals{p: alice, err: nil}, namespaces: stubNamespaces{ns: liveShop(), err: nil},
		authz: gate, denials: denials,
	}

	ok, err := r.CanRead(t.Context(), alice.ID, readerNotification(shop, "opentofu:shop/network"))
	if ok || err != nil {
		t.Fatalf("CanRead = %t, %v, want a refusal and no error", ok, err)
	}

	got, err := r.ScopeRefusal(t.Context(), alice.ID, shop)
	if err != nil || got != notify.ReasonCreatorAddress {
		t.Fatalf("ScopeRefusal = %q, %v, want %q", got, err, notify.ReasonCreatorAddress)
	}

	if len(denials.entries) != 2 || denials.entries[0].Reason != reasonAddress ||
		denials.entries[1].Reason != reasonAddress {
		t.Fatalf("denial entries = %+v, want two with the reason %q", denials.entries, reasonAddress)
	}
}

// listedRules is a store whose every namespace has a list with one address.
type listedRules struct{ ipallow.Rules }

func (listedRules) NamespaceList(context.Context, namespace.Name) (ipallow.List, error) {
	list, err := ipallow.ParseList([]string{"192.0.2.1"})
	if err != nil {
		return list, fmt.Errorf("parse the list: %w", err)
	}

	return list, nil
}
