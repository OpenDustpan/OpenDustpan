package access_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// coverFixture seeds an account administrator, a person bob, and two service
// principals: svc-ops holds an operator action and svc-plain holds only a
// viewer role, so only svc-plain is covered by the administrator.
func coverFixture(t *testing.T) (*fixture, identity.Principal) {
	t.Helper()

	f := newFixture(t)
	acct := f.accountAdministrator(t, "acct")
	f.person(t, "bob")
	f.installationService(t, "prn-svc-ops", "svc-ops")
	f.installationService(t, "prn-svc-plain", "svc-plain")
	f.grant(t, prn("svc-ops"), access.RoleInstallationOperator, identity.ServerObject())
	f.grant(t, prn("svc-plain"), access.RoleViewer, identity.ServerObject())

	return f, acct
}

// TestGrantCoverRefusesDirect tests the cover check of a direct grant with no
// change between the checks. Both the check of the service before the write
// and the check in the write transaction refuse the grant here: the test
// shows the result of the cover rule, not which layer stopped it.
func TestGrantCoverRefusesDirect(t *testing.T) {
	t.Parallel()

	f, acct := coverFixture(t)

	_, err := f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.PrincipalObject("prn-svc-plain"), Role: access.RoleTokenManager, Subject: prn("bob"),
	})
	if err != nil {
		t.Fatalf("covering direct grant: %v", err)
	}

	_, err = f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.PrincipalObject("prn-svc-ops"), Role: access.RoleTokenManager, Subject: prn("bob"),
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("non-covering direct grant: err = %v, want ErrEscalation", err)
	}
}

// TestGrantCoverChangeBetweenChecksDirect tests the layer in the write
// transaction. The reach of the target grows after the check of the service
// passed and before the write took its locks: only the check in the write
// transaction can see it, and it must refuse the grant.
func TestGrantCoverChangeBetweenChecksDirect(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	acct := f.accountAdministrator(t, "acct")
	f.person(t, "bob")
	f.installationService(t, "prn-svc-race", "svc-race")
	f.grant(t, prn("svc-race"), access.RoleViewer, identity.ServerObject())
	svc, _, _ := racingService(t, f, once(func() {
		fence, e := storetest.GrantWrite(t, f.store, identity.ServerObject(), time.Unix(1, 0), "grant:raced")
		id := grantID(prn("svc-race"), access.RoleViewer, identity.ServerObject())
		if revokeErr := f.store.RevokeGrant(t.Context(), id, fence, e, nil); revokeErr != nil {
			t.Errorf("racing revoke: %v", revokeErr)
		}
		f.grant(t, prn("svc-race"), access.RoleInstallationOperator, identity.ServerObject())
	}))

	read, err := svc.GrantWithProofForTest(t.Context(), testEntry(), acct, access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.PrincipalObject("prn-svc-race"), Role: access.RoleTokenManager, Subject: prn("bob"),
	})
	if read != nil {
		t.Fatal("refused grant returned a cover proof")
	}

	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("direct grant after racing reach change: err = %v, want ErrEscalation", err)
	}

	assertNoGrants(t, f, prn("bob"), identity.PrincipalObject("prn-svc-race"))
}

// TestGrantCoverRefusesGroup tests the cover check of a grant to a group with
// no change between the checks. See TestGrantCoverRefusesDirect for the layer.
func TestGrantCoverRefusesGroup(t *testing.T) {
	t.Parallel()

	f, acct := coverFixture(t)
	group := f.group(t, "holders")

	_, err := f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.PrincipalObject("prn-svc-plain"), Role: access.RoleTokenManager, Subject: group,
	})
	if err != nil {
		t.Fatalf("covering group grant: %v", err)
	}

	_, err = f.svc.Grant(t.Context(), testEntry(), acct, access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.PrincipalObject("prn-svc-ops"), Role: access.RoleTokenManager, Subject: group,
	})
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("non-covering group grant: err = %v, want ErrEscalation", err)
	}
}

// TestGrantCoverChangeBetweenChecksGroup tests the layer in the write
// transaction for a grant to a group. See
// TestGrantCoverChangeBetweenChecksDirect.
func TestGrantCoverChangeBetweenChecksGroup(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	acct := f.accountAdministrator(t, "acct")
	group := f.group(t, "holders")
	f.installationService(t, "prn-svc-race", "svc-race")
	f.grant(t, prn("svc-race"), access.RoleViewer, identity.ServerObject())
	svc, _, _ := racingService(t, f, once(func() {
		f.grant(t, prn("svc-race"), access.RoleInstallationOperator, identity.ServerObject())
	}))

	read, err := svc.GrantWithProofForTest(t.Context(), testEntry(), acct, access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.PrincipalObject("prn-svc-race"), Role: access.RoleTokenManager, Subject: group,
	})
	if read != nil {
		t.Fatal("refused grant returned a cover proof")
	}

	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("group grant after racing reach change: err = %v, want ErrEscalation", err)
	}

	assertNoGrants(t, f, group, identity.PrincipalObject("prn-svc-race"))
}

// txStore marks the span of each grant write: while CreateGrant runs, its
// check runs in the write transaction.
type txStore struct {
	*sqlite.Store

	inWrite *atomic.Bool
}

func (s txStore) CreateGrant(
	ctx context.Context, g access.Grant, fence namespace.Fence, e audit.Entry, check access.GrantCheck,
) error {
	s.inWrite.Store(true)
	defer s.inWrite.Store(false)

	return s.Store.CreateGrant(ctx, g, fence, e, check)
}

// poolReach is every pool port of the reach. It fails the test when a read
// comes while a grant write runs: the check in the write transaction must
// read through the reads of the transaction only.
type poolReach struct {
	*sqlite.Store

	t       *testing.T
	inWrite *atomic.Bool
}

func (p poolReach) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	p.trip("GetPrincipal")

	return p.Store.GetPrincipal(ctx, id)
}

func (p poolReach) GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error) {
	p.trip("GetPrincipalBySubject")

	return p.Store.GetPrincipalBySubject(ctx, subject)
}

func (p poolReach) ListNamespacePrincipals(
	ctx context.Context, ns namespace.Name, q principal.Query,
) ([]principal.Principal, int64, error) {
	p.trip("ListNamespacePrincipals")

	return p.Store.ListNamespacePrincipals(ctx, ns, q)
}

func (p poolReach) UnitObjects(ctx context.Context, ids []string) (map[string]identity.Object, error) {
	p.trip("UnitObjects")

	return p.Store.UnitObjects(ctx, ids)
}

func (p poolReach) UnitID(ctx context.Context, obj identity.Object) (string, bool, error) {
	p.trip("UnitID")

	return p.Store.UnitID(ctx, obj)
}

// poolCollections is the collection port of the reach, with the same guard
// as poolReach.
type poolCollections struct {
	access.UnitCollections

	pool poolReach
}

func (p poolCollections) CollectionOf(ctx context.Context, unit identity.Object) (string, bool, error) {
	p.pool.trip("CollectionOf")

	return p.UnitCollections.CollectionOf(ctx, unit)
}

func (p poolCollections) CollectionID(ctx context.Context, col identity.Object) (string, bool, error) {
	p.pool.trip("CollectionID")

	return p.UnitCollections.CollectionID(ctx, col)
}

func (p poolReach) GrantsOf(ctx context.Context, subject access.Subject) ([]access.Grant, error) {
	p.trip("GrantsOf")

	return p.Store.GrantsOf(ctx, subject)
}

func (p poolReach) SubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	p.trip("SubjectsOf")

	return p.Store.SubjectsOf(ctx, subject)
}

func (p poolReach) GetRoles(ctx context.Context, ids []string) ([]access.Role, error) {
	p.trip("GetRoles")

	return p.Store.GetRoles(ctx, ids)
}

func (p poolReach) trip(read string) {
	p.t.Helper()

	if p.inWrite.Load() {
		p.t.Errorf("pool port read %q inside the write transaction", read)
	}
}

// poolService builds a service of f whose reach ports are all pool ports that
// fail the test while a grant write runs.
func poolService(t *testing.T, f *fixture) *access.Service {
	t.Helper()

	var inWrite atomic.Bool

	return poolServiceOver(t, f, txStore{Store: f.store, inWrite: &inWrite}, &inWrite)
}

// hiddenReachService is poolService over a store whose grant check reads do
// not implement ReachReads.
func hiddenReachService(t *testing.T, f *fixture) *access.Service {
	t.Helper()

	var inWrite atomic.Bool

	return poolServiceOver(t, f, readsHidingStore{txStore{Store: f.store, inWrite: &inWrite}}, &inWrite)
}

// poolServiceOver builds the service over st.
func poolServiceOver(t *testing.T, f *fixture, st access.Store, inWrite *atomic.Bool) *access.Service {
	t.Helper()

	pool := poolReach{Store: f.store, t: t, inWrite: inWrite}
	units := poolCollections{UnitCollections: f.units, pool: pool}

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now:   nil,
		Store: st, Callers: pool, Collections: units, Units: pool, Principals: pool,
	})
	if err != nil {
		t.Fatalf("new authorizer: %v", err)
	}

	svc, err := access.NewService(access.ServiceConfig{
		Store: st, Directory: pool, Namespaces: f.store, Authorizer: authz,
		Reach: access.ReachConfig{
			Grants: pool, Roles: pool, Callers: pool, Principals: pool, Collections: units,
			Units: pool, Settings: access.FixedSettings(true),
			Now: nil,
		},
		Now: nil, NewID: nil,
		BootstrapAdmins: []string{"admin"}, Settings: nil, LimitGroups: nil,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return svc
}

// placedEntry is the audit entry of a write in the namespace acme.
func placedEntry() audit.Entry {
	e := testEntry()
	e.Namespace = "acme"
	e.At = time.Unix(0, 0)
	e.Object = "acme"
	e.Action = "test:setup"
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess

	return e
}

// placed is a unit and the collection that it is in.
type placed struct {
	unit identity.Object
	col  identity.Object
}

// placedUnit makes the collection "blue" and a stack in it, in the store and
// in the fake of f, and returns the unit with its stable ID and the
// collection with its ID.
func placedUnit(t *testing.T, f *fixture) placed {
	t.Helper()

	ctx := t.Context()
	at := time.Unix(0, 0)

	ns, err := f.store.GetNamespace(ctx, "acme")
	if err != nil {
		t.Fatalf("namespace: %v", err)
	}

	c := collection.Collection{CreatedAt: at, ID: "col-blue", Ref: collection.Ref{Namespace: "acme", Name: "blue"}}
	err = f.store.CreateCollection(ctx, c, ns.Fence(), placedEntry())
	if err != nil {
		t.Fatalf("create collection: %v", err)
	}

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("stack ref: %v", err)
	}

	st := stack.Stack{
		NamespaceID: "", CreatedAt: at, UpdatedAt: at, Tags: map[string]string{}, Ref: ref,
		ID: "stk-web-prod", Version: 0,
	}

	placement := stack.Placement{Collection: c.Ref, CollectionID: c.ID, Entry: placedEntry()}

	err = f.store.CreateStackPlaced(ctx, st, placement, ns.Fence())
	if err != nil {
		t.Fatalf("create placed stack: %v", err)
	}

	obj, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	unit := obj.WithUnitID("stk-web-prod")
	f.units[unit.WithUnitID("").String()] = "blue"

	return placed{unit: unit, col: identity.CollectionObject("acme", "blue").WithCollectionID("col-blue")}
}

// TestGrantCoverReadsNoPoolPortInWriteTransaction tests that the check in the
// write transaction reads no pool port. Each reach port fails the test when
// it is read while the write runs. A grant check that calls the service
// reach (the mistake of reading s. for w. in grantCheck) fails here, also
// when the pool ports give the same answer as the transaction.
func TestGrantCoverReadsNoPoolPortInWriteTransaction(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		group  bool
		placed bool
	}{
		{name: "direct grant", group: false, placed: false},
		{name: "grant to a group", group: true, placed: false},
		{name: "reach through a unit in a collection", group: false, placed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f, acct := coverFixture(t)
			subject := prn("bob")

			if tc.group {
				subject = f.group(t, "holders")
			}

			target := "prn-svc-plain"

			if tc.placed {
				// The service holds viewer on a unit and on its collection: the
				// cover check resolves both through the unit and collection
				// reads of the transaction.
				f.installationService(t, "prn-svc-unit", "svc-unit")
				p := placedUnit(t, f)
				f.grant(t, prn("svc-unit"), access.RoleViewer, p.unit)
				f.grant(t, prn("svc-unit"), access.RoleViewer, p.col)

				target = "prn-svc-unit"
			}

			_, err := poolService(t, f).Grant(t.Context(), testEntry(), acct, access.GrantInput{
				ExpiresAt: nil,
				Object:    identity.PrincipalObject(target), Role: access.RoleTokenManager, Subject: subject,
			})
			if err != nil {
				t.Fatalf("covering grant: %v", err)
			}
		})
	}
}

// hiddenReach hides the ReachReads methods of the reads in the write
// transaction: it keeps the GrantReads and the one principal read of the
// check of the caller, and no other read of the reach.
type hiddenReach struct {
	access.GrantReads

	reads access.ReachReads
}

func (h hiddenReach) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	return h.reads.GetPrincipal(ctx, id)
}

// errNoReachReads is the failure of a store whose reads lack ReachReads.
var errNoReachReads = errors.New("the store reads do not implement ReachReads")

// readsHidingStore gives the grant check reads that implement GrantReads but
// not ReachReads.
type readsHidingStore struct {
	txStore
}

func (s readsHidingStore) CreateGrant(
	ctx context.Context, g access.Grant, fence namespace.Fence, e audit.Entry, check access.GrantCheck,
) error {
	return s.txStore.CreateGrant(ctx, g, fence, e, func(ctx context.Context, reads access.GrantReads) error {
		rr, ok := reads.(access.ReachReads)
		if !ok {
			return errNoReachReads
		}

		return check(ctx, hiddenReach{GrantReads: reads, reads: rr})
	})
}

// TestMemberAddCoverCheckedInWriteTransaction tests the cover check of a
// member add with a covering and a non-covering caller and with a revoke that
// commits between the read and the write. The revoke commits after the check
// of the service before the write and before the member add takes its write
// transaction; the test expects an error that wraps the denied error of the
// identity package and no membership.
func TestMemberAddCoverCheckedInWriteTransaction(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()

	acct := f.accountAdministrator(t, "acct")
	f.person(t, "bob")
	f.installationService(t, "prn-svc-race", "svc-race")
	f.grant(t, prn("svc-race"), access.RoleViewer, identity.ServerObject())

	ops := f.group(t, "operators")
	f.grant(t, ops, access.RoleTokenManager, identity.PrincipalObject("prn-svc-race"))

	principals := f.principals(t)

	// Covering caller adds a member to the group - should succeed.
	_, err := principals.AddMember(ctx, testEntry(), acct, ops.ID, "prn-bob")
	if err != nil {
		t.Fatalf("covering member add: %v", err)
	}

	// Non-covering caller (no account-admin role) adds a member - should fail.
	nonCovering := f.person(t, "carol")
	_, err = principals.AddMember(ctx, testEntry(), nonCovering, ops.ID, "prn-carol")
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("non-covering member add: err = %v, want ErrEscalation", err)
	}

	// Race: a revoke commits between the check before the write and the write
	// transaction. The check before the write sees the viewer role, so it
	// passes. The concurrent revoke removes the viewer role and grants the
	// operator role. The check in the write transaction must see the operator
	// role and refuse because the account administrator does not cover the
	// operator reach.
	f.person(t, "dave")
	svc, _, raceStore := racingService(t, f, once(func() {
		fence, e := storetest.GrantWrite(t, f.store, identity.ServerObject(), time.Unix(1, 0), "grant:raced")
		id := grantID(prn("svc-race"), access.RoleViewer, identity.ServerObject())
		if revokeErr := f.store.RevokeGrant(t.Context(), id, fence, e, nil); revokeErr != nil {
			t.Errorf("racing revoke: %v", revokeErr)
		}
		f.grant(t, prn("svc-race"), access.RoleInstallationOperator, identity.ServerObject())
	}))

	racingPrincipals := f.principalsWith(t, svc, raceStore)
	_, err = racingPrincipals.AddMember(ctx, testEntry(), acct, ops.ID, "prn-dave")
	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("member add after racing reach change: err = %v, want ErrEscalation", err)
	}

	// Verify no membership was added.
	members, _, err := f.store.ListMembers(ctx, ops.ID, principal.Query{
		After: "", Low: "", High: "", Limit: principal.MaxLimit + 1, InstallationOnly: false,
	})
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	found := false
	for _, m := range members {
		if m.PrincipalID == "prn-dave" {
			found = true
			break
		}
	}
	if found {
		t.Fatal("membership was added despite cover failure")
	}
}

// TestGrantCoverRefusesWhenReadsLackReach tests that a grant check whose reads
// do not implement ReachReads fails closed: the grant is refused with
// ErrEscalation, the cause names the missing reach read, and no pool port is
// read in the write transaction.
func TestGrantCoverRefusesWhenReadsLackReach(t *testing.T) {
	t.Parallel()

	f, acct := coverFixture(t)
	in := access.GrantInput{
		ExpiresAt: nil,
		Object:    identity.PrincipalObject("prn-svc-plain"), Role: access.RoleTokenManager, Subject: prn("bob"),
	}

	read, err := hiddenReachService(t, f).GrantWithProofForTest(t.Context(), testEntry(), acct, in)
	if read != nil {
		t.Fatal("refused grant returned a cover proof")
	}

	if !errors.Is(err, access.ErrEscalation) {
		t.Fatalf("Grant error = %v, want ErrEscalation", err)
	}

	if !errors.Is(err, access.ErrNoReachReadInWriteForTest) {
		t.Fatalf("Grant error = %v, want the cause errNoReachReadInWrite", err)
	}

	assertNoGrants(t, f, in.Subject, in.Object)
}

// The store checks cover before it detects the duplicate grant.
func TestGrantCoverDuplicateReturnsNoProof(t *testing.T) {
	t.Parallel()

	f, acct := coverFixture(t)
	in := access.GrantInput{
		ExpiresAt: nil, Object: identity.PrincipalObject("prn-svc-plain"),
		Role: access.RoleTokenManager, Subject: prn("bob"),
	}
	f.grant(t, in.Subject, in.Role, in.Object)

	read, err := f.svc.GrantWithProofForTest(t.Context(), testEntry(), acct, in)
	if !errors.Is(err, access.ErrAlreadyExists) {
		t.Fatalf("duplicate grant error = %v, want ErrAlreadyExists", err)
	}

	if read != nil {
		t.Fatal("duplicate grant returned a cover proof")
	}
}

func grantCoverApprovedReach(
	t *testing.T, f *fixture, acct identity.Principal, subject access.Subject,
) (func() []access.HeldAction, placed) {
	t.Helper()

	f.installationService(t, "prn-svc-unit", "renamed-service")
	p := placedUnit(t, f)
	role := f.customRole(t, identity.ActionUnitReadOutputs, identity.ActionUnitRead)
	f.grant(t, prn("svc-unit"), role.ID, p.unit)
	// Preflight sees only the unit. The write also sees the collection.
	svc, _, _ := racingService(t, f, once(func() {
		f.grant(t, prn("svc-unit"), role.ID, p.col)
	}))

	read, err := svc.GrantWithProofForTest(t.Context(), testEntry(), acct, access.GrantInput{
		ExpiresAt: nil, Object: identity.PrincipalObject("prn-svc-unit"),
		Role: access.RoleTokenManager, Subject: subject,
	})
	if err != nil {
		t.Fatalf("grant token-manager: %v", err)
	}

	if read == nil {
		t.Fatal("grant token-manager returned no cover proof")
	}

	// A later change must not affect the approved pairs.
	f.grant(t, prn("svc-unit"), access.RoleInstallationOperator, identity.ServerObject())

	return read, p
}

func TestGrantCoverApprovedReach(t *testing.T) {
	t.Parallel()

	t.Run("direct", func(t *testing.T) {
		t.Parallel()

		f, acct := coverFixture(t)
		checkGrantCoverApprovedReach(t, f, acct, prn("bob"))
	})
	t.Run("group", func(t *testing.T) {
		t.Parallel()

		f, acct := coverFixture(t)
		checkGrantCoverApprovedReach(t, f, acct, f.group(t, "holders"))
	})
}

func checkGrantCoverApprovedReach(t *testing.T, f *fixture, acct identity.Principal, subject access.Subject) {
	t.Helper()

	read, p := grantCoverApprovedReach(t, f, acct, subject)
	want := []access.HeldAction{
		{Action: identity.ActionUnitRead, Object: p.col},
		{Action: identity.ActionUnitRead, Object: p.unit},
		{Action: identity.ActionUnitReadOutputs, Object: p.col},
		{Action: identity.ActionUnitReadOutputs, Object: p.unit},
	}

	if got := read(); !slices.Equal(got, want) {
		t.Fatalf("approved reach = %v, want %v", got, want)
	}
}

func TestGrantCoverApprovedReachCopy(t *testing.T) {
	t.Parallel()

	f, acct := coverFixture(t)
	read, _ := grantCoverApprovedReach(t, f, acct, prn("bob"))
	got := read()
	if len(got) == 0 {
		t.Fatal("approved reach is empty")
	}

	want := slices.Clone(got)
	got[0] = access.HeldAction{Action: identity.ActionPrincipalManageTokens, Object: identity.ServerObject()}
	if again := read(); !slices.Equal(again, want) {
		t.Fatalf("approved reach after the copy changed = %v, want %v", again, want)
	}
}

// The same transaction reads refuse a token-manager grant in
// TestGrantCoverRefusesWhenReadsLackReach.
func TestGrantViewerNeedsNoReachReads(t *testing.T) {
	t.Parallel()

	f, acct := coverFixture(t)
	read, err := hiddenReachService(t, f).GrantWithProofForTest(t.Context(), testEntry(), acct, access.GrantInput{
		ExpiresAt: nil, Object: identity.ServerObject(), Role: access.RoleViewer, Subject: prn("bob"),
	})
	if err != nil {
		t.Fatalf("grant viewer without reach reads: %v", err)
	}

	if read != nil {
		t.Fatal("viewer grant returned a cover proof")
	}
}
