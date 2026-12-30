package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/housekeepingtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// grantSweepWorld holds a store with one namespace and grants that have an
// expiry in the past.
type grantSweepWorld struct {
	store  *sqlite.Store
	ns     namespace.Namespace
	now    time.Time
	grants []string
}

// newGrantSweepWorld opens a store and gives the namespace acme count grants
// whose expiry is one hour before now.
func newGrantSweepWorld(t *testing.T, count int) *grantSweepWorld {
	t.Helper()

	store, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	now := time.Date(2031, time.March, 4, 5, 6, 7, 0, time.UTC)
	ns := namespace.Namespace{
		CreatedAt: now.Add(-48 * time.Hour), ID: namespace.NewID(), Name: "acme", PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 0,
	}

	if createErr := store.CreateNamespace(t.Context(), ns); createErr != nil {
		t.Fatalf("create namespace: %v", createErr)
	}

	got, err := store.GetNamespace(t.Context(), ns.Name)
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	w := &grantSweepWorld{store: store, ns: got, now: now, grants: nil}
	expiry := now.Add(-time.Hour)

	for i := range count {
		g := access.Grant{
			ExpiresAt: &expiry,
			CreatedAt: now.Add(-24 * time.Hour),
			Condition: nil,
			Object:    identity.NamespaceObject(got.Name),
			ID:        "grt-sweep-" + string(rune('a'+i)),
			Role:      access.RoleViewer,
			CreatedBy: "admin",
			Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: "prn-sweep-" + string(rune('a'+i))},
		}

		entry := grantSweepEntry(got.Name, "admin", now.Add(-24*time.Hour))
		if grantErr := store.CreateGrant(t.Context(), g, got.Fence(), entry, nil); grantErr != nil {
			t.Fatalf("create grant %s: %v", g.ID, grantErr)
		}

		w.grants = append(w.grants, g.ID)
	}

	return w
}

// grantSweepEntry returns a valid audit entry of the namespace ns.
func grantSweepEntry(ns namespace.Name, subject string, at time.Time) audit.Entry {
	return audit.Entry{
		At: at, Namespace: ns, Subject: subject, IDPSubject: "", TokenID: "",
		Action: string(identity.ActionNamespaceManageAccess), Object: "grant:test", Version: "",
		ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}
}

// sweeper returns the sweep of the world with the period every.
func (w *grantSweepWorld) sweeper(t *testing.T, maxPerRun int, every time.Duration) *grantExpirySweeper {
	t.Helper()

	purpose := namedPurpose(t, grantExpiryPurpose)

	return w.sweeperWith(
		t, maxPerRun, every, housekeepingtest.Allowing(purpose.Subject(), identity.ActionServerExpireGrants),
		housekeepingtest.NewAuditLog(),
	)
}

// sweeperWith returns the sweep of the world with the authorizer authz and the
// installation audit log denials.
func (w *grantSweepWorld) sweeperWith(
	t *testing.T, maxPerRun int, every time.Duration, authz identity.Authorizer, denials audit.ServerStore,
) *grantExpirySweeper {
	t.Helper()

	housekeeper, err := housekeepingPrincipalOf(grantExpiryPurpose)
	if err != nil {
		t.Fatalf("principal of the purpose: %v", err)
	}

	return &grantExpirySweeper{
		expirer:    w.store,
		namespaces: fakeSweepNamespaces{list: []namespace.Namespace{w.ns}, err: nil},
		principal:  housekeeper,
		authorizer: authz,
		audit:      denials,
		now:        func() time.Time { return w.now },
		logger:     slog.New(slog.DiscardHandler),
		maxPerRun:  maxPerRun,
		every:      every,
		cursor:     atomic.Int64{},
	}
}

// ended returns how many grants of the world the store no longer holds.
func (w *grantSweepWorld) ended(t *testing.T) int {
	t.Helper()

	ended := 0

	for _, id := range w.grants {
		_, err := w.store.GetGrant(t.Context(), id)

		if err != nil && !errors.Is(err, access.ErrNotFound) {
			t.Fatalf("get grant %s: %v", id, err)
		}

		if err != nil {
			ended++
		}
	}

	return ended
}

// entries returns how many audit entries the subject of the sweep wrote.
func (w *grantSweepWorld) entries(t *testing.T) int {
	t.Helper()

	purpose := namedPurpose(t, grantExpiryPurpose)

	page, err := w.store.List(t.Context(), w.ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}

	n := 0

	for i := range page.Entries {
		if page.Entries[i].Subject == purpose.Subject() {
			n++
		}
	}

	return n
}

// TestGrantExpirySweepPurposeAndPeriod proves the schedule name, the period and
// the bound of a run, and that the principal of the sweep is in the closed list.
func TestGrantExpirySweepPurposeAndPeriod(t *testing.T) {
	t.Parallel()

	if grantExpiryScheduleName != "grant-expire" || grantExpiryEvery != time.Minute || grantExpiryMaxPerRun != 500 {
		t.Fatalf("schedule = %s every %s for %d grants, want grant-expire every 1m0s for 500 grants",
			grantExpiryScheduleName, grantExpiryEvery, grantExpiryMaxPerRun)
	}

	purpose, ok := principal.HousekeepingPurposeNamed("grant-expiry")
	if !ok || purpose.Subject() != "housekeeping:grant-expiry" {
		t.Fatalf("purpose grant-expiry = %+v, found %v", purpose, ok)
	}
}

// TestGrantExpirySweepEndsAndWritesAnEntryForEach proves that one run ends
// each grant past its expiry with one entry for each grant, and that a run
// with nothing to end writes no entry.
func TestGrantExpirySweepEndsAndWritesAnEntryForEach(t *testing.T) {
	t.Parallel()

	w := newGrantSweepWorld(t, 3)
	s := w.sweeper(t, 500, time.Second)

	s.sweepOnce(t.Context())

	if got := w.ended(t); got != 3 {
		t.Fatalf("ended grants = %d, want 3", got)
	}

	if got := w.entries(t); got != 3 {
		t.Fatalf("entries after the first run = %d, want 3: one for each ended grant", got)
	}

	w.checkEntriesNameGrants(t)

	s.sweepOnce(t.Context())

	if got := w.entries(t); got != 3 {
		t.Fatalf("entries after a run with nothing to end = %d, want 3: an empty run writes no entry", got)
	}
}

// checkEntriesNameGrants proves that each grant of the world has one entry of
// the sweep that names it.
func (w *grantSweepWorld) checkEntriesNameGrants(t *testing.T) {
	t.Helper()

	purpose := namedPurpose(t, grantExpiryPurpose)

	page, err := w.store.List(t.Context(), w.ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}

	named := make(map[string]int, len(w.grants))

	for i := range page.Entries {
		if page.Entries[i].Subject == purpose.Subject() {
			named[page.Entries[i].ObjectID]++
		}
	}

	for _, id := range w.grants {
		if named[id] != 1 {
			t.Fatalf("entries of the sweep that name grant %s = %d, want 1", id, named[id])
		}
	}
}

// TestGrantExpirySweepEndsAnInstallationGrant proves that a run also ends a
// grant on the installation that is past its expiry, and writes its entry in
// the installation scope.
// addInstallationGrant stores a grant on the installation that ended one hour
// before the time of the world, and returns it.
func (w *grantSweepWorld) addInstallationGrant(t *testing.T, id string) access.Grant {
	t.Helper()

	expiry := w.now.Add(-time.Hour)
	g := access.Grant{
		ExpiresAt: &expiry,
		CreatedAt: w.now.Add(-24 * time.Hour),
		Condition: nil,
		Object:    identity.ServerObject(),
		ID:        id,
		Role:      access.RoleViewer,
		CreatedBy: "admin",
		Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: "prn-" + id},
	}

	entry := grantSweepEntry(audit.ServerScope, "admin", w.now.Add(-24*time.Hour))
	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}

	err := w.store.CreateGrant(t.Context(), g, fence, entry, nil)
	if err != nil {
		t.Fatalf("create installation grant %s: %v", id, err)
	}

	return g
}

func TestGrantExpirySweepEndsAnInstallationGrant(t *testing.T) {
	t.Parallel()

	w := newGrantSweepWorld(t, 0)
	g := w.addInstallationGrant(t, "grt-sweep-server")

	w.sweeper(t, 500, time.Second).sweepOnce(t.Context())

	_, err := w.store.GetGrant(t.Context(), g.ID)
	if !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("installation grant after the run: err = %v, want ErrNotFound", err)
	}

	purpose := namedPurpose(t, grantExpiryPurpose)

	page, err := w.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list entries of @server: %v", err)
	}

	n := 0

	for i := range page.Entries {
		e := page.Entries[i]
		if e.Subject != purpose.Subject() || e.ObjectID != g.ID {
			continue
		}

		n++

		if e.Action != string(identity.ActionServerExpireGrants) {
			t.Fatalf("entry action = %q, want %q", e.Action, identity.ActionServerExpireGrants)
		}

		if !strings.HasPrefix(e.Object, access.GrantRef(g)) {
			t.Fatalf("entry object = %q, want the reference of grant %s", e.Object, g.ID)
		}
	}

	if n != 1 {
		t.Fatalf("entries of the sweep in @server that name the grant = %d, want 1", n)
	}
}

// TestGrantExpirySweepInstallationSpendsTheBudget proves that the grants that
// the sweep ends on the installation count against the limit of the run: one
// installation grant and three namespace grants with a limit of 2 end one
// grant of the namespace, not two.
func TestGrantExpirySweepInstallationSpendsTheBudget(t *testing.T) {
	t.Parallel()

	w := newGrantSweepWorld(t, 3)
	g := w.addInstallationGrant(t, "grt-sweep-server")

	w.sweeper(t, 2, time.Second).sweepOnce(t.Context())

	_, err := w.store.GetGrant(t.Context(), g.ID)
	if !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("installation grant after the run: err = %v, want ErrNotFound", err)
	}

	if got := w.ended(t); got != 1 {
		t.Fatalf("ended grants of the namespace after the run = %d, want 1: the installation grant used one of 2", got)
	}
}

type countedGrantExpirer struct {
	access.GrantExpirer

	calls int
}

func (x *countedGrantExpirer) ExpireGrants(
	ctx context.Context, fence namespace.Fence, now time.Time, limit int, e audit.Entry,
) ([]string, error) {
	x.calls++

	return x.GrantExpirer.ExpireGrants(ctx, fence, now, limit, e)
}

func TestGrantExpirySweepDeniedEndsNothing(t *testing.T) {
	t.Parallel()

	subject := namedPurpose(t, grantExpiryPurpose).Subject()
	authz := housekeepingtest.Allowing(subject, identity.ActionServerExpireGrants)
	w := newGrantSweepWorld(t, 3)
	denials := housekeepingtest.NewAuditLog()
	s := w.sweeperWith(t, 500, time.Second, authz, denials)
	// A successful run must not give authority to the next run.
	w.now = w.now.Add(-2 * time.Hour)
	s.sweepOnce(t.Context())
	w.now = w.now.Add(2 * time.Hour)
	authz.Revoke(subject, identity.ActionServerExpireGrants, identity.ServerObject())
	checkRefusedExpiryRun(t, w, s, denials)
}

func TestGrantExpirySweepFailedReadEndsNothing(t *testing.T) {
	t.Parallel()

	w := newGrantSweepWorld(t, 1)
	denials := housekeepingtest.NewAuditLog()
	s := w.sweeperWith(t, 500, time.Second, undecidedAuthorizer{}, denials)
	checkRefusedExpiryRun(t, w, s, denials)
}

func checkRefusedExpiryRun(
	t *testing.T, w *grantSweepWorld, s *grantExpirySweeper, denials *housekeepingtest.AuditLog,
) {
	t.Helper()

	g := w.addInstallationGrant(t, "grt-sweep-refused")
	x := &countedGrantExpirer{GrantExpirer: w.store, calls: 0}
	s.expirer = x
	s.sweepOnce(t.Context())

	if x.calls != 0 || w.ended(t) != 0 || w.entries(t) != 0 {
		t.Fatal("a refused run called the store, ended a grant or wrote a namespace entry")
	}
	if _, err := w.store.GetGrant(t.Context(), g.ID); err != nil {
		t.Fatalf("installation grant after refusal: %v", err)
	}

	checkExpiryDenial(t, denials.Entries())
}

func checkExpiryDenial(t *testing.T, entries []audit.Entry) {
	t.Helper()

	if len(entries) != 1 {
		t.Fatalf("installation denials = %d, want one", len(entries))
	}
	e := entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Kind != audit.KindSecurity || e.Namespace != audit.ServerScope ||
		e.Object != identity.ServerObject().String() || e.Action != string(identity.ActionServerExpireGrants) ||
		e.Subject != namedPurpose(t, grantExpiryPurpose).Subject() || e.PrincipalKind != audit.PrincipalKindService ||
		e.Reason != "end of expired grants denied: no grant of server:expire-grants" {
		t.Fatal("wrong installation denial for the grant expiry principal")
	}
}

// TestGrantExpirySweepBoundsARun proves that one run ends at most maxPerRun
// grants and the next run ends the rest.
func TestGrantExpirySweepBoundsARun(t *testing.T) {
	t.Parallel()

	w := newGrantSweepWorld(t, 3)
	s := w.sweeper(t, 2, time.Second)

	for _, want := range []int{2, 3, 3} {
		s.sweepOnce(t.Context())

		if got := w.ended(t); got != want {
			t.Fatalf("ended grants after a run = %d, want %d", got, want)
		}
	}
}

// TestGrantExpirySweepWorkersEndEachGrantOnce proves that two workers under one
// lease end each grant once: the store holds one entry for each ended grant,
// and the ticks are not in two operations with one key.
func TestGrantExpirySweepWorkersEndEachGrantOnce(t *testing.T) {
	t.Parallel()

	w := newGrantSweepWorld(t, 3)

	servers := make([]*Server, 0, 2)

	for _, owner := range []string{"a", "b"} {
		srv := testServer(w.store.DurableOperations(), owner)
		srv.grantExpiry = w.sweeper(t, 500, scheduleTestEvery)
		srv.now = func() time.Time { return w.now }
		servers = append(servers, srv)
	}

	ctx, cancel := context.WithTimeout(t.Context(), scheduleTestDeadline)
	defer cancel()

	var wg sync.WaitGroup

	for _, srv := range servers {
		pair := newPair(t, srv)

		for _, r := range []func(context.Context){pair.Sched.Run, pair.Run.Run} {
			wg.Go(func() { r(ctx) })
		}
	}

	waitForTwoRuns(t, servers[0], kindGrantExpiry)
	cancel()
	wg.Wait()

	if got := w.ended(t); got != 3 {
		t.Fatalf("ended grants = %d, want 3", got)
	}

	if got := w.entries(t); got != 3 {
		t.Fatalf(
			"entries of the sweep = %d, want 3: each grant ends once, with one entry, and an empty run writes none",
			got,
		)
	}

	checkTickKeysOnce(t, servers[0], kindGrantExpiry)
}

// TestGrantExpirySweepScheduleListed proves that the schedule and the kind exist
// with a sweeper, and not without one.
func TestGrantExpirySweepScheduleListed(t *testing.T) {
	t.Parallel()

	w := newGrantSweepWorld(t, 0)
	srv := testServer(w.store.DurableOperations(), "a")

	for _, spec := range srv.jobSchedules() {
		if spec.Name == grantExpiryScheduleName {
			t.Fatalf("schedule %s listed without a sweeper", spec.Name)
		}
	}

	srv.grantExpiry = w.sweeper(t, 500, grantExpiryEvery)

	found := false

	for _, spec := range srv.jobSchedules() {
		if spec.Name == grantExpiryScheduleName && spec.Kind == kindGrantExpiry && spec.Interval == time.Minute {
			found = true
		}
	}

	if !found {
		t.Fatalf("schedules = %+v, want %s every minute", srv.jobSchedules(), grantExpiryScheduleName)
	}

	kinds := 0

	for _, k := range srv.jobKinds() {
		if k.Kind == durable.Kind(kindGrantExpiry) {
			kinds++
		}
	}

	if kinds != 1 {
		t.Fatalf("kinds of %s = %d, want 1", kindGrantExpiry, kinds)
	}
}

// TestGrantExpirySweepServerEntryTemplate proves the template of the entries of
// the installation: the scope @server, the action server:expire-grants and the
// installation object. The store replaces the object of each entry with the
// grant reference, so only this test sees the object of the template.
func TestGrantExpirySweepServerEntryTemplate(t *testing.T) {
	t.Parallel()

	w := newGrantSweepWorld(t, 0)
	e := w.sweeper(t, 500, time.Second).serverEntry(w.now)

	if e.Namespace != audit.ServerScope {
		t.Fatalf("template scope = %q, want %q", e.Namespace, audit.ServerScope)
	}

	if e.Action != string(identity.ActionServerExpireGrants) {
		t.Fatalf("template action = %q, want %q", e.Action, identity.ActionServerExpireGrants)
	}

	if e.Object != identity.ServerObject().String() {
		t.Fatalf("template object = %q, want %q", e.Object, identity.ServerObject().String())
	}
}
