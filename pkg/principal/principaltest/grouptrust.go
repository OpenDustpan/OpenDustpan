package principaltest

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// groupTrustCase is one case of the port principal.GroupTrustStore.
type groupTrustCase struct {
	test func(t *testing.T, s principal.Store)
	name string
}

// groupTrustCases returns the cases of the port principal.GroupTrustStore.
// Run runs them with the other cases of a store.
func groupTrustCases() []groupTrustCase {
	return []groupTrustCase{
		{name: "a new group is not trusted", test: testGroupTrustNewGroup},
		{name: "the trust of a group round trips and clears", test: testGroupTrustRoundTrip},
		{name: "a trust change appends one entry with the old and new value", test: testGroupTrustAudit},
		{name: "an update of a group keeps its trust", test: testGroupTrustSurvivesUpdate},
		{name: "a group that is made again is not trusted", test: testGroupTrustRecreatedGroup},
		{name: "a trust change of a missing group is ErrNotFound", test: testGroupTrustMissingGroup},
		{name: "a trust change of a directory group is ErrManagedByDirectory", test: testGroupTrustDirectoryGroup},
		{name: "a trust change with a nil check is ErrInvalid and writes nothing", test: testGroupTrustNilCheck},
		{name: "a trust change with a refusing check writes nothing", test: testGroupTrustCheckRefuses},
		{name: "the check of a trust change reads the grants of the group", test: testGroupTrustCheckReads},
		{name: "a trust change with an entry that the audit log refuses writes nothing", test: testGroupTrustBadEntry},
		{name: "the trust of more than the limit of groups is ErrInvalid", test: testGroupTrustLimit},
		{name: "a group ID that is SQL text changes no trust", test: testGroupTrustSQLText},
		{name: "concurrent trust changes are each audited and the last one is stored", test: testGroupTrustConcurrent},
	}
}

// trustedBy returns the trust that the subject by set at the minute.
func trustedBy(t *testing.T, by string, minute int) principal.GroupTrust {
	t.Helper()

	trust, err := principal.NewGroupTrust(by, at(minute))
	if err != nil {
		t.Fatalf("new trust: %v", err)
	}

	return trust
}

func mustSetTrust(t *testing.T, s principal.Store, groupID string, trust principal.GroupTrust) {
	t.Helper()

	if err := s.SetGroupTrust(t.Context(), groupID, trust, entry(), coverAllowCheck); err != nil {
		t.Fatalf("set the trust of %s: %v", groupID, err)
	}
}

func trustsOf(t *testing.T, s principal.Store, ids ...string) map[string]principal.GroupTrust {
	t.Helper()

	got, err := s.GroupTrusts(t.Context(), ids)
	if err != nil {
		t.Fatalf("read the trusts of %v: %v", ids, err)
	}

	return got
}

// requireNoTrust fails when a group of ids is trusted.
func requireNoTrust(t *testing.T, s principal.Store, ids ...string) {
	t.Helper()

	if got := trustsOf(t, s, ids...); len(got) != 0 {
		t.Fatalf("trusts = %+v, want none", got)
	}
}

func testGroupTrustNewGroup(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))
	requireNoTrust(t, s, "grp-1", "grp-unknown")
	requireNoTrust(t, s)
}

func testGroupTrustRoundTrip(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))
	mustCreateGroup(t, s, newGroup("grp-2", "dev"))
	mustSetTrust(t, s, "grp-1", trustedBy(t, "ann", 3))

	got := trustsOf(t, s, "grp-1", "grp-2")
	if len(got) != 1 || got["grp-1"].SetBy() != "ann" || !got["grp-1"].SetAt().Equal(at(3)) {
		t.Fatalf("trusts = %+v, want grp-1 trusted by ann at %v only", got, at(3))
	}

	mustSetTrust(t, s, "grp-1", trustedBy(t, "olga", 4))

	if got := trustsOf(t, s, "grp-1")["grp-1"]; got.SetBy() != "olga" || !got.SetAt().Equal(at(4)) {
		t.Fatalf("trust = %+v, want the second setter and time", got)
	}

	mustSetTrust(t, s, "grp-1", principal.GroupTrust{})
	requireNoTrust(t, s, "grp-1", "grp-2")
}

func testGroupTrustAudit(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))

	steps := []struct {
		trust    principal.GroupTrust
		old, new string
	}{
		{trust: trustedBy(t, "ann", 3), old: "off", new: "on"},
		{trust: trustedBy(t, "ann", 4), old: "on", new: "on"},
		{trust: principal.GroupTrust{}, old: "on", new: "off"},
		{trust: principal.GroupTrust{}, old: "off", new: "off"},
	}

	for i, step := range steps {
		n := len(auditEntries(t, s))
		mustSetTrust(t, s, "grp-1", step.trust)

		got := entriesAfter(t, s, n)
		if len(got) != 1 {
			t.Fatalf("step %d: entries = %+v, want one", i, got)
		}

		found := slices.ContainsFunc(got[0].Changes, func(c audit.Change) bool {
			return c.Key == principal.GroupTrustChangeKey && c.Old != nil && *c.Old == step.old && c.New == step.new
		})
		if !found || got[0].Subject != entry().Subject {
			t.Fatalf("step %d: entry = %+v, want the change from %s to %s", i, got[0], step.old, step.new)
		}
	}
}

func testGroupTrustSurvivesUpdate(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))
	mustSetTrust(t, s, "grp-1", trustedBy(t, "ann", 3))

	g, err := s.GetGroup(t.Context(), "grp-1")
	if err != nil {
		t.Fatalf("get group: %v", err)
	}

	g.Name, g.UpdatedAt = "platform", at(5)
	if err := s.UpdateGroup(t.Context(), g, entry(), nil); err != nil {
		t.Fatalf("update group: %v", err)
	}

	if got := trustsOf(t, s, "grp-1")["grp-1"]; got.SetBy() != "ann" {
		t.Fatalf("trust after an update = %+v, want it kept", got)
	}
}

// testGroupTrustRecreatedGroup proves that a trust belongs to the ID of a
// group and not to its name.
func testGroupTrustRecreatedGroup(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))
	mustSetTrust(t, s, "grp-1", trustedBy(t, "ann", 3))
	mustDeleteGroup(t, s, "grp-1")
	mustCreateGroup(t, s, newGroup("grp-2", "ops"))
	requireNoTrust(t, s, "grp-1", "grp-2")
}

func testGroupTrustMissingGroup(t *testing.T, s principal.Store) {
	t.Helper()

	n := len(auditEntries(t, s))

	err := s.SetGroupTrust(t.Context(), "grp-missing", trustedBy(t, "ann", 3), entry(), coverAllowCheck)
	if !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))
	mustDeleteGroup(t, s, "grp-1")
	n += 2

	err = s.SetGroupTrust(t.Context(), "grp-1", trustedBy(t, "ann", 3), entry(), coverAllowCheck)
	if !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("a deleted group: err = %v, want ErrNotFound", err)
	}

	if got := len(auditEntries(t, s)); got != n {
		t.Fatalf("entries = %d, want %d: a refused change appends none", got, n)
	}
}

func testGroupTrustDirectoryGroup(t *testing.T, s principal.Store) {
	t.Helper()

	g := newGroup("grp-1", "ops")
	g.Source = principal.SourceSCIM
	mustCreateGroup(t, s, g)

	err := s.SetGroupTrust(t.Context(), "grp-1", trustedBy(t, "ann", 3), entry(), coverAllowCheck)
	if !errors.Is(err, principal.ErrManagedByDirectory) {
		t.Fatalf("err = %v, want ErrManagedByDirectory", err)
	}

	requireNoTrust(t, s, "grp-1")
}

func testGroupTrustNilCheck(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))
	n := len(auditEntries(t, s))

	err := s.SetGroupTrust(t.Context(), "grp-1", trustedBy(t, "ann", 3), entry(), nil)
	if !errors.Is(err, principal.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}

	requireNoTrust(t, s, "grp-1")
	requireNoEntryAfter(t, s, n)
}

func testGroupTrustCheckRefuses(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))
	mustSetTrust(t, s, "grp-1", trustedBy(t, "ann", 3))
	n := len(auditEntries(t, s))

	refuse := func(context.Context, principal.GroupReads) error { return errMemberCheck }

	for _, trust := range []principal.GroupTrust{trustedBy(t, "olga", 4), {}} {
		if err := s.SetGroupTrust(t.Context(), "grp-1", trust, entry(), refuse); !errors.Is(err, errMemberCheck) {
			t.Fatalf("err = %v, want the error of the check", err)
		}
	}

	if got := trustsOf(t, s, "grp-1")["grp-1"]; got.SetBy() != "ann" {
		t.Fatalf("trust = %+v, want the value before the refused changes", got)
	}

	requireNoEntryAfter(t, s, n)
}

// testGroupTrustCheckReads proves that the check gets the reads that the cover
// check of access.Service needs.
func testGroupTrustCheckReads(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))

	calls := 0
	check := func(_ context.Context, r principal.GroupReads) error {
		calls++

		if _, ok := r.(access.ReachReads); !ok {
			t.Errorf("the reads %T do not implement access.ReachReads", r)
		}

		return nil
	}

	if err := s.SetGroupTrust(t.Context(), "grp-1", trustedBy(t, "ann", 3), entry(), check); err != nil {
		t.Fatalf("set the trust: %v", err)
	}

	if calls != 1 {
		t.Fatalf("the check ran %d times, want 1", calls)
	}
}

func testGroupTrustBadEntry(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))

	bad := entry()
	bad.Action = ""

	if err := s.SetGroupTrust(t.Context(), "grp-1", trustedBy(t, "ann", 3), bad, coverAllowCheck); err == nil {
		t.Fatal("a trust change with an entry that is not valid succeeded")
	}

	requireNoTrust(t, s, "grp-1")
}

func testGroupTrustLimit(t *testing.T, s principal.Store) {
	t.Helper()

	ids := make([]string, principal.MaxLimit+1)
	for i := range ids {
		ids[i] = "grp-" + strconv.Itoa(i)
	}

	if _, err := s.GroupTrusts(t.Context(), ids); !errors.Is(err, principal.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}

	if _, err := s.GroupTrusts(t.Context(), ids[1:]); err != nil {
		t.Fatalf("the limit itself: %v", err)
	}
}

func testGroupTrustSQLText(t *testing.T, s principal.Store) {
	t.Helper()

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))

	for _, id := range []string{"' OR '1'='1", "grp-1'; UPDATE groups SET trusted_by = 'x' --", "%", "grp-_"} {
		err := s.SetGroupTrust(t.Context(), id, trustedBy(t, "ann", 3), entry(), coverAllowCheck)
		if !errors.Is(err, principal.ErrNotFound) {
			t.Fatalf("ID %q: err = %v, want ErrNotFound", id, err)
		}

		requireNoTrust(t, s, id)
	}

	requireNoTrust(t, s, "grp-1")
}

// testGroupTrustConcurrent runs trust changes of one group at once. Each one
// writes its entry, each old value is the value that the entry before it
// stored, and the stored trust is the one of the last entry.
func testGroupTrustConcurrent(t *testing.T, s principal.Store) {
	t.Helper()

	const writers = 8

	mustCreateGroup(t, s, newGroup("grp-1", "ops"))
	n := len(auditEntries(t, s))

	trusts := make([]principal.GroupTrust, writers)
	for i := range trusts {
		if i%2 == 0 {
			trusts[i] = trustedBy(t, "ann", 3)
		}
	}

	errs := make([]error, writers)

	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			errs[i] = s.SetGroupTrust(t.Context(), "grp-1", trusts[i], entry(), coverAllowCheck)
		})
	}

	wg.Wait()

	if err := errors.Join(errs...); err != nil {
		t.Fatalf("concurrent trust changes: %v", err)
	}

	got := entriesAfter(t, s, n)
	if len(got) != writers {
		t.Fatalf("entries = %d, want %d", len(got), writers)
	}

	last := "off"

	for i := range got {
		c := got[i].Changes[len(got[i].Changes)-1]
		if c.Key != principal.GroupTrustChangeKey || c.Old == nil || *c.Old != last {
			t.Fatalf("entry %d: change = %+v, want the old value %s", i, c, last)
		}

		last = c.New
	}

	if trusted := len(trustsOf(t, s, "grp-1")) == 1; trusted != (last == "on") {
		t.Fatalf("trusted = %t, want the value of the last entry %s", trusted, last)
	}
}

func requireNoEntryAfter(t *testing.T, s principal.Store, n int) {
	t.Helper()

	if got := entriesAfter(t, s, n); len(got) != 0 {
		t.Fatalf("entries = %+v, want none", got)
	}
}

// protectAll is a protected-group check that protects each group.
func protectAll(_ context.Context, ids []string) (map[string]bool, error) {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}

	return out, nil
}

// trustWorld makes the world of the claims with eng mapped for source, and
// marks eng as trusted from the identity provider.
func trustWorld(t *testing.T, fx GroupClaimsFixture, source principal.MembershipSource) {
	t.Helper()

	claimsWorld(t, fx)

	if source != claimSource {
		fx.Mapping.SetMapping(t, source, claimSourceID, "eng-team", engGroup)
	}

	mustSetTrust(t, fx.Store, engGroup, trustedBy(t, "ann", 3))
}

// requireTrustedAdd proves that a claim of source adds the person to a
// protected group that trusts the identity provider, and that the entry names
// the setter of the trust.
func requireTrustedAdd(
	t *testing.T, fx GroupClaimsFixture, source principal.MembershipSource,
	protected func(context.Context, []string) (map[string]bool, error),
) {
	t.Helper()

	trustWorld(t, fx, source)
	n := len(auditEntries(t, fx.Store))

	res, err := fx.WithProtected(protected).ApplyGroupClaims(t.Context(), entry(), claimsFor(source, "eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Added, []string{engGroup}) || len(res.Refused) != 0 {
		t.Fatalf("result = %+v, want grp-eng added", res)
	}

	if m, ok := memberOf(t, fx.Store, engGroup); !ok || m.Source != source ||
		m.State != principal.MembershipStateActive {
		t.Fatalf("membership = %+v (present %t), want an active membership of the source", m, ok)
	}

	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Action != principal.AuditActionClaimAdd {
		t.Fatalf("entries = %+v, want one add", got)
	}

	if !slices.ContainsFunc(got[0].Changes, func(c audit.Change) bool {
		return c.Key == "trustedBy" && c.New == "ann"
	}) {
		t.Fatalf("add changes = %+v, want the setter of the trust", got[0].Changes)
	}
}

func testTrustedProtectedAdd(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireTrustedAdd(t, fx, claimSource, protectAll)
}

func testTrustedProtectedAddSCIM(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireTrustedAdd(t, fx, principal.MembershipSourceSCIM, protectAll)
}

func testTrustedProtectedAddLDAP(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireTrustedAdd(t, fx, principal.MembershipSourceLDAP, protectAll)
}

// requireTrustedClosedRefused proves that trust never opens a group that a
// person closed to the identity provider.
func requireTrustedClosedRefused(t *testing.T, fx GroupClaimsFixture, source principal.MembershipSource) {
	t.Helper()

	trustWorld(t, fx, source)
	closeGroup(t, fx)

	n := len(auditEntries(t, fx.Store))

	res, err := fx.WithProtected(protectAll).ApplyGroupClaims(t.Context(), entry(), claimsFor(source, "eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Refused, []string{engGroup}) || len(res.Added) != 0 {
		t.Fatalf("result = %+v, want grp-eng refused", res)
	}

	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied ||
		!hasReason(got[0].Changes, "the group is closed to the identity provider") {
		t.Fatalf("entries = %+v, want one denied entry with the closed reason", got)
	}
}

func testTrustedClosedRefused(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireTrustedClosedRefused(t, fx, claimSource)
}

func testTrustedClosedRefusedSCIM(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireTrustedClosedRefused(t, fx, principal.MembershipSourceSCIM)
}

func testTrustedClosedRefusedLDAP(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()
	requireTrustedClosedRefused(t, fx, principal.MembershipSourceLDAP)
}

// testClearedTrustRefuses proves that a protected group refuses the add again
// after a person clears the trust.
func testClearedTrustRefuses(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	trustWorld(t, fx, claimSource)
	mustSetTrust(t, fx.Store, engGroup, principal.GroupTrust{})

	n := len(auditEntries(t, fx.Store))

	res, err := fx.WithProtected(protectAll).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Refused, []string{engGroup}) || len(res.Added) != 0 {
		t.Fatalf("result = %+v, want grp-eng refused", res)
	}

	got := entriesAfter(t, fx.Store, n)
	if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied || !hasReason(got[0].Changes, "the group is protected") {
		t.Fatalf("entries = %+v, want one denied entry with the protected reason", got)
	}
}

// testTrustOfAnotherGroupRefuses proves that the trust of one group does not
// open another protected group.
func testTrustOfAnotherGroupRefuses(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	trustWorld(t, fx, claimSource)

	res, err := fx.WithProtected(protectAll).ApplyGroupClaims(t.Context(), entry(), claims("eng-team", "ops-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Added, []string{engGroup}) || !slices.Equal(res.Refused, []string{opsGroup}) {
		t.Fatalf("result = %+v, want grp-eng added and grp-ops refused", res)
	}
}

// testTrustedCoverRefuses proves that the trust of a group does not lift the
// cover rule: the reach of the member still decides.
func testTrustedCoverRefuses(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	trustWorld(t, fx, claimSource)

	refuse := func(context.Context, identity.Principal, string) principal.MemberCheck {
		return func(context.Context, principal.GroupReads) error { return errMemberCheck }
	}

	res, err := fx.WithCover(refuse).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	if !slices.Equal(res.Refused, []string{engGroup}) || len(res.Added) != 0 {
		t.Fatalf("result = %+v, want grp-eng refused", res)
	}
}

// testTrustedRemovalSuspends proves that trust applies to an add only: a
// removal from a protected group still suspends the membership.
func testTrustedRemovalSuspends(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	mustSetTrust(t, fx.Store, opsGroup, trustedBy(t, "ann", 3))
	apply(t, fx, claims("eng-team", "ops-team"))

	n := len(auditEntries(t, fx.Store))

	res, err := fx.WithProtected(protectedOps).ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	if err != nil {
		t.Fatalf("ApplyGroupClaims: %v", err)
	}

	requireSuspendedOps(t, fx, res, n, "the group is protected")
}

// testTrustRace runs a claim that adds the person to a protected group while a
// person clears the trust. The order of the entries decides the result: an add
// after the clear never happens.
func testTrustRace(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	trustWorld(t, fx, claimSource)

	raceClaims(t, fx, func(ctx context.Context) error {
		return fx.Store.SetGroupTrust(ctx, engGroup, principal.GroupTrust{}, entry(), coverAllowCheck)
	}, func(e *audit.Entry) bool {
		return slices.ContainsFunc(
			e.Changes,
			func(c audit.Change) bool { return c.Key == principal.GroupTrustChangeKey },
		)
	})
}

// testCloseRace is testTrustRace for a person that closes the trusted group to
// the identity provider.
func testCloseRace(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	trustWorld(t, fx, claimSource)

	g, err := fx.Store.GetGroup(t.Context(), engGroup)
	if err != nil {
		t.Fatalf("get group: %v", err)
	}

	g.ClosedToIdentityProvider, g.UpdatedAt = true, time.Date(2026, time.October, 13, 21, 5, 0, 0, time.UTC)

	raceClaims(t, fx, func(ctx context.Context) error {
		return fx.Store.UpdateGroup(ctx, g, entry(), nil)
	}, func(e *audit.Entry) bool { return e.Action == entry().Action })
}

// raceClaims runs change and a claim for the protected group eng at once. It
// fails when the add follows the entry of change, which isChange finds, or
// when the membership does not match the entry of the claim.
func raceClaims(
	t *testing.T, fx GroupClaimsFixture, change func(ctx context.Context) error, isChange func(e *audit.Entry) bool,
) {
	t.Helper()

	n := len(auditEntries(t, fx.Store))
	applier := fx.WithProtected(protectAll)

	var (
		wg                  sync.WaitGroup
		changeErr, claimErr error
	)

	start := make(chan struct{})

	wg.Go(func() {
		<-start
		changeErr = change(t.Context())
	})
	wg.Go(func() {
		<-start
		_, claimErr = applier.ApplyGroupClaims(t.Context(), entry(), claims("eng-team"))
	})
	close(start)
	wg.Wait()

	if err := errors.Join(changeErr, claimErr); err != nil {
		t.Fatalf("race: %v", err)
	}

	changed, added := -1, -1

	got := entriesAfter(t, fx.Store, n)
	for i := range got {
		switch {
		case got[i].Action == principal.AuditActionClaimAdd:
			added = i
		case got[i].Action != principal.AuditActionClaimRefuse && isChange(&got[i]):
			changed = i
		default:
		}
	}

	if len(got) != 2 || changed < 0 {
		t.Fatalf("entries = %+v, want the change and one claim entry", got)
	}

	if added > changed {
		t.Fatal("the claim added the member after the change committed")
	}

	if _, member := memberOf(t, fx.Store, engGroup); member != (added >= 0) {
		t.Fatalf("member = %t, want it to match the add entry (index %d)", member, added)
	}
}

// testFailedAuditTrust proves that the trust and its audit entry commit
// together: the append itself fails, and neither a set nor a clear stays.
func testFailedAuditTrust(t *testing.T, fx GroupClaimsFixture) {
	t.Helper()

	claimsWorld(t, fx)
	mustSetTrust(t, fx.Store, opsGroup, trustedBy(t, "ann", 3))
	fx.BreakAuditAppends(t)

	err := fx.Store.SetGroupTrust(t.Context(), engGroup, trustedBy(t, "ann", 4), entry(), coverAllowCheck)
	if err == nil {
		t.Fatal("a set of the trust with a failed audit write returned no error")
	}

	err = fx.Store.SetGroupTrust(t.Context(), opsGroup, principal.GroupTrust{}, entry(), coverAllowCheck)
	if err == nil {
		t.Fatal("a clear of the trust with a failed audit write returned no error")
	}

	got := trustsOf(t, fx.Store, engGroup, opsGroup)
	if got[engGroup].Trusted() || !got[opsGroup].Trusted() {
		t.Fatalf("trusts = %+v, want grp-ops trusted and grp-eng not", got)
	}
}
