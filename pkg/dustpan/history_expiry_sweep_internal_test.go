package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/jobexpiry"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/housekeepingtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// historyExpirySubject is the subject of the housekeeping principal of the sweep.
const historyExpirySubject = "housekeeping:history-retention"

// storedExpiry is the sweep that the wiring of the server makes, over a store with
// one log version, and the clock of the server.
type storedExpiry struct {
	env     artifactEnv
	sweeper *historyExpirySweeper
	grants  *housekeepingtest.Grants
	unit    identity.Object
	end     time.Time
	now     time.Time
}

func newStoredExpiry(t *testing.T) *storedExpiry {
	t.Helper()

	w := &storedExpiry{
		env: artifactWiring(t), sweeper: nil, grants: housekeepingtest.NewGrants(), unit: identity.Object{},
		end: history.ExpiresAt(time.Unix(0, 0).UTC(), history.DefaultRetention), now: time.Time{},
	}
	w.now = w.end

	setArtifactBlobStore(t, w.env.cfg)
	seedArtifactRouteJobWithLog(t, w.env)

	w.unit = w.job(t).Spec.Unit
	w.grants.Grant(historyExpirySubject, identity.ActionUnitRedact, w.unit)

	w.env.cfg.authorizer = w.grants
	w.env.cfg.now = func() time.Time { return w.now }

	sweeper, err := newHistoryExpirySweeper(w.env.cfg, w.env.svc)
	if err != nil || sweeper == nil {
		t.Fatalf("newHistoryExpirySweeper = %v, %v, want a sweeper", sweeper, err)
	}

	w.sweeper = sweeper

	return w
}

func (w *storedExpiry) job(t *testing.T) job.Job {
	t.Helper()

	j, err := w.env.store.Jobs().Get(t.Context(), artifactRouteJob)
	if err != nil {
		t.Fatalf("read the job: %v", err)
	}

	return j
}

// entries returns the audit entries of the sweep, newest first.
func (w *storedExpiry) entries(t *testing.T) []audit.Entry {
	t.Helper()

	page, err := w.env.store.List(t.Context(), w.env.ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	return slices.DeleteFunc(page.Entries, func(e audit.Entry) bool { return e.Subject != historyExpirySubject })
}

// wantUnreadable checks that nobody can open the log.
func (w *storedExpiry) wantUnreadable(t *testing.T) {
	t.Helper()

	reads, ok, err := newJobArtifactStore(w.env.svc, w.env.cfg)
	if err != nil || !ok || reads == nil {
		t.Fatalf("artifact store = %v, %v", ok, err)
	}

	if content, openErr := reads.OpenLog(t.Context(), w.env.ns.Name, artifactRouteLog); openErr == nil {
		t.Fatalf("OpenLog after the sweep gave content, want an error (close: %v)", content.Close())
	}
}

// sweep runs the sweep once and checks its result.
func (w *storedExpiry) sweep(t *testing.T, want historyExpiryResult) {
	t.Helper()

	got, err := w.sweeper.sweepOnce(t.Context())
	if err != nil || got != want {
		t.Fatalf("sweepOnce = %+v, %v, want %+v", got, err, want)
	}
}

// TestHistoryExpirySweepRedactsAnExpiredLog proves that the sweep of the server
// redacts a log version at the end of its period and not before, with one audit
// entry of the housekeeping principal, and that nobody can read the log after.
func TestHistoryExpirySweepRedactsAnExpiredLog(t *testing.T) {
	t.Parallel()

	w := newStoredExpiry(t)

	w.now = w.end.Add(-time.Second)
	w.sweep(t, historyExpiryResult{Plans: 0, Logs: 0, Skipped: 0, Failed: 0})

	w.now = w.end
	w.sweep(t, historyExpiryResult{Plans: 0, Logs: 1, Skipped: 0, Failed: 0})

	j := w.job(t)
	if v := job.LogVersionOf(&j, artifactRouteLog); v == nil || !v.RedactedAt.Equal(w.end) {
		t.Fatalf("log version after the sweep = %+v, want it redacted at %s", v, w.end)
	}

	entries := w.entries(t)
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeSuccess ||
		entries[0].Action != string(identity.ActionUnitRedact) || entries[0].Reason != history.RetentionReason ||
		entries[0].ObjectID != artifactRouteLog {
		t.Fatalf("audit entries = %+v, want one redaction of the log at the end of its period", entries)
	}

	w.wantUnreadable(t)
	w.sweep(t, historyExpiryResult{Plans: 0, Logs: 0, Skipped: 0, Failed: 0})

	if got := len(w.entries(t)); got != 1 {
		t.Fatalf("audit entries after a run with no work = %d, want 1", got)
	}
}

// TestHistoryExpirySweepNeedsItsGrant proves that the sweep changes nothing with no
// stored grant, and writes one denied entry.
func TestHistoryExpirySweepNeedsItsGrant(t *testing.T) {
	t.Parallel()

	w := newStoredExpiry(t)
	w.grants.Revoke(historyExpirySubject, identity.ActionUnitRedact, w.unit)

	w.sweep(t, historyExpiryResult{Plans: 0, Logs: 0, Skipped: 0, Failed: 1})

	j := w.job(t)
	if v := job.LogVersionOf(&j, artifactRouteLog); v == nil || !v.RedactedAt.IsZero() {
		t.Fatalf("log version after a denied sweep = %+v, want it kept", v)
	}

	if entries := w.entries(t); len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("audit entries = %+v, want one denied entry", entries)
	}
}

// TestHistoryExpirySweepNeedsItsPorts proves that a server with no blob store has no
// sweep and no schedule, and that a server with a sweep lists both parts.
func TestHistoryExpirySweepNeedsItsPorts(t *testing.T) {
	t.Parallel()

	env := artifactWiring(t)

	none, err := newHistoryExpirySweeper(env.cfg, env.svc)
	if err != nil || none != nil {
		t.Fatalf("newHistoryExpirySweeper with no blob store = %v, %v, want none", none, err)
	}

	srv := testServer(env.store.DurableOperations(), "a")
	if len(srv.historyExpirySchedule()) != 0 || len(srv.historyExpiryKind()) != 0 {
		t.Fatal("a server with no sweep has its schedule or its kind")
	}

	srv.historyExpiry = newStoredExpiry(t).sweeper

	listed := slices.ContainsFunc(srv.jobSchedules(), func(s durable.ScheduleSpec) bool {
		return s.Name == "history-expire" && s.Interval == 10*time.Minute
	})
	runs := slices.ContainsFunc(srv.jobKinds(), func(k durable.KindSpec) bool { return k.Kind == kindHistoryExpiry })

	if !listed || !runs {
		t.Fatalf("schedule listed: %t, kind listed: %t, want both", listed, runs)
	}
}

// TestNewServerRunsTheHistoryExpirySweep proves that a server over the built-in store
// has the sweep on its schedule.
func TestNewServerRunsTheHistoryExpirySweep(t *testing.T) {
	t.Parallel()

	env := artifactWiring(t)
	setArtifactBlobStore(t, env.cfg)

	st := openSQLiteForJobTokens(t)
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close the store: %v", closeErr)
		}
	})

	authn, err := identity.NewStaticToken("admin", artifactRouteToken)
	if err != nil {
		t.Fatalf("authenticator: %v", err)
	}

	srv, err := NewServer(
		WithInstallation(
			"eu-west",
		),
		WithBuiltinStore(st),
		WithSettings(st.SettingStore(), access.SettingDeclarations(), nil),
		WithBlobStore(env.cfg.blobStore),
		WithAuthenticator(authn),
		WithSecretWrapper(env.cfg.secretWrapper),
		WithLogger(slog.New(slog.DiscardHandler)),
	)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	if !slices.ContainsFunc(srv.jobSchedules(), func(s durable.ScheduleSpec) bool {
		return s.Name == historyExpiryScheduleName
	}) {
		t.Fatalf("schedules = %+v, want %s", srv.jobSchedules(), historyExpiryScheduleName)
	}
}

// fakeExpiry is the ports of a sweep with items in memory. Expire removes an item
// from the list, unless fail holds an error for it.
type fakeExpiry struct {
	items map[namespace.Name][]jobexpiry.Item
	// logs are the log versions of the namespace acme. The other items are plans.
	logs    []jobexpiry.Item
	fail    map[string]error
	ends    map[string]time.Time
	expired []string
	// units maps an item to the ID of its unit, and tries holds each call of Expire.
	units map[string]string
	tries []string
}

// ListExpired implements jobexpiry.Store.
func (f *fakeExpiry) ListExpired(_ context.Context, q jobexpiry.Query) ([]jobexpiry.Item, error) {
	items := f.items[q.Namespace]
	if q.Kind == secret.ItemKindJobLog {
		items = nil

		// Only one namespace has the logs, so that no other one redacts them.
		if q.Namespace == "acme" {
			items = f.logs
		}
	}

	var out []jobexpiry.Item

	for _, item := range items {
		if item.ID > q.After.ID && len(out) < q.Limit && !slices.Contains(f.expired, item.ID) {
			out = append(out, item)
		}
	}

	return out, nil
}

// Plan implements expiredRecords.
func (f *fakeExpiry) Plan(_ context.Context, ns namespace.Name, id string) (job.ArtifactRecord, error) {
	var (
		rec  job.ArtifactRecord
		plan job.PlanRef
	)

	unit, err := identity.UnitObject(opentofuTool, ns, "network")
	if err != nil {
		return rec, err
	}

	plan.ID, plan.ExpiresAt = id, f.ends[id]
	rec.Unit, rec.Plan = unit.WithUnitID(f.units[id]), &plan

	return rec, nil
}

// Log implements expiredRecords.
func (f *fakeExpiry) Log(ctx context.Context, ns namespace.Name, id string) (job.ArtifactRecord, error) {
	rec, err := f.Plan(ctx, ns, id)
	if err != nil {
		return rec, err
	}

	var log job.LogRef

	log.ID, log.ExpiresAt = id, f.ends[id]
	rec.Plan, rec.Log = nil, &log

	return rec, nil
}

// Expire implements itemExpirer.
func (f *fakeExpiry) Expire(
	_ context.Context, _ identity.Object, r history.Redaction, _ []string, _ namespace.Fence,
) (history.Redaction, error) {
	f.tries = append(f.tries, r.Item.Item)

	if err := f.fail[r.Item.Item]; err != nil {
		return history.Redaction{}, err
	}

	f.expired = append(f.expired, r.Item.Item)

	return r, nil
}

// fakeExpiryClock is the time of the sweeps with items in memory.
func fakeExpiryClock() time.Time { return time.Date(2031, time.March, 4, 5, 6, 7, 0, time.UTC) }

// newFakeExpiry returns a sweep over the namespaces acme and beta, which hold the
// plans ids, and its ports.
func newFakeExpiry(maxPerRun int, acme, beta []string) (*historyExpirySweeper, *fakeExpiry) {
	f := &fakeExpiry{
		items: map[namespace.Name][]jobexpiry.Item{}, logs: nil, fail: map[string]error{}, ends: map[string]time.Time{},
		expired: nil, units: map[string]string{}, tries: nil,
	}
	list := make([]namespace.Namespace, 0, 2)

	for name, ids := range map[namespace.Name][]string{"acme": acme, "beta": beta} {
		for _, id := range ids {
			f.items[name] = append(f.items[name], jobexpiry.Item{ID: id, ExpiresMs: 1})
			f.ends[id], f.units[id] = fakeExpiryClock(), "unt-"+id
		}
	}

	for _, name := range []namespace.Name{"acme", "beta"} {
		var ns namespace.Namespace

		ns.Name = name
		list = append(list, ns)
	}

	return &historyExpirySweeper{
		expired: f, records: f, expirer: f, namespaces: fakeSweepNamespaces{list: list, err: nil},
		now: fakeExpiryClock, logger: slog.New(slog.DiscardHandler), maxPerRun: maxPerRun,
		every: historyExpiryEvery, cursor: atomic.Int64{},
		mu: sync.Mutex{}, places: map[historyExpiryList]jobexpiry.Item{},
	}, f
}

// TestHistoryExpirySweepGoesOnAfterAnError proves which error stops the namespace, and
// that no error stops the other namespace.
func TestHistoryExpirySweepGoesOnAfterAnError(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		err  error
		want historyExpiryResult
		left []string
	}{
		"a step still writes": {
			history.ErrInProgress, historyExpiryResult{Plans: 2, Logs: 0, Skipped: 1, Failed: 0}, []string{"a2", "b1"},
		},
		"another run was first": {
			history.ErrRedacted, historyExpiryResult{Plans: 2, Logs: 0, Skipped: 1, Failed: 0}, []string{"a2", "b1"},
		},
		"one item is damaged": {
			errReadFailed, historyExpiryResult{Plans: 2, Logs: 0, Skipped: 0, Failed: 1}, []string{"a2", "b1"},
		},
		"no grant": {
			identity.ErrDenied, historyExpiryResult{Plans: 2, Logs: 0, Skipped: 0, Failed: 1}, []string{"a2", "b1"},
		},
		"a stale fence": {
			namespace.ErrFenced, historyExpiryResult{Plans: 1, Logs: 0, Skipped: 0, Failed: 1}, []string{"b1"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			sweeper, ports := newFakeExpiry(10, []string{"a1", "a2"}, []string{"b1"})
			ports.fail["a1"] = tt.err

			got, err := sweeper.sweepOnce(t.Context())
			if err != nil || got != tt.want || !slices.Equal(ports.expired, tt.left) {
				t.Fatalf(
					"sweepOnce = %+v, %v with %v redacted, want %+v with %v",
					got,
					err,
					ports.expired,
					tt.want,
					tt.left,
				)
			}
		})
	}
}

// errReadFailed is an error of one item that says nothing about the others.
var errReadFailed = errors.New("the item is damaged")

// TestHistoryExpirySweepChecksTheRecord proves that the time in the lookup row alone
// never redacts an item: the record of the item must say that its period ended.
func TestHistoryExpirySweepChecksTheRecord(t *testing.T) {
	t.Parallel()

	sweeper, ports := newFakeExpiry(10, []string{"a1", "a2"}, nil)
	ports.ends["a1"], ports.ends["a2"] = fakeExpiryClock().Add(time.Millisecond), time.Time{}

	got, err := sweeper.sweepOnce(t.Context())
	if err != nil || got.Failed != 2 || len(ports.expired) != 0 {
		t.Fatalf("sweepOnce = %+v, %v with %v redacted, want two failures", got, err, ports.expired)
	}
}

// TestHistoryExpirySweepIsBoundedAndFair proves the bound of one run, and that a
// namespace with many items does not stop the other one for more than one run.
func TestHistoryExpirySweepIsBoundedAndFair(t *testing.T) {
	t.Parallel()

	sweeper, ports := newFakeExpiry(2, []string{"a1", "a2", "a3", "a4", "a5"}, []string{"b1"})

	for _, want := range [][]string{
		{"a1", "a2"},
		{"a1", "a2", "b1", "a3"},
		{"a1", "a2", "b1", "a3", "a4", "a5"},
	} {
		if _, err := sweeper.sweepOnce(t.Context()); err != nil || !slices.Equal(ports.expired, want) {
			t.Fatalf("redacted = %v, %v, want %v", ports.expired, err, want)
		}
	}
}

// TestHistoryExpirySweepAsksAUnitOnce proves that a unit that refuses the principal does
// not stop the other units of its namespace, and that it gives one denied entry for each
// run. A namespace whose units all refuse gives a bounded number of entries, and the next
// run goes on after them.
func TestHistoryExpirySweepAsksAUnitOnce(t *testing.T) {
	t.Parallel()

	sweeper, ports := newFakeExpiry(100, []string{"a1", "a2", "a3"}, nil)
	ports.units["a2"] = ports.units["a1"]
	ports.fail["a1"], ports.fail["a2"] = identity.ErrDenied, identity.ErrDenied

	got, err := sweeper.sweepOnce(t.Context())
	if want := (historyExpiryResult{Plans: 1, Logs: 0, Skipped: 0, Failed: 2}); err != nil || got != want {
		t.Fatalf("sweepOnce = %+v, %v, want %+v", got, err, want)
	}

	if !slices.Equal(ports.tries, []string{"a1", "a3"}) {
		t.Fatalf("tries = %v, want one of the unit that refuses and one of the other", ports.tries)
	}

	many := make([]string, 0, 3*historyExpiryMaxDenied)
	for i := range 3 * historyExpiryMaxDenied {
		many = append(many, fmt.Sprintf("a%02d", i))
	}

	sweeper, ports = newFakeExpiry(100, many, nil)
	for _, id := range many[:len(many)-1] {
		ports.fail[id] = identity.ErrDenied
	}

	if _, err := sweeper.sweepOnce(t.Context()); err != nil || len(ports.tries) != historyExpiryMaxDenied+1 {
		t.Fatalf("tries = %v, %v, want %d", ports.tries, err, historyExpiryMaxDenied+1)
	}

	place := historyExpiryList{namespace: "acme", kind: secret.ItemKindPlan}
	if got := sweeper.places[place].ID; got != many[historyExpiryMaxDenied] {
		t.Fatalf("the next run starts after %q, want the last refusal %q", got, many[historyExpiryMaxDenied])
	}

	for range 2 {
		if _, err := sweeper.sweepOnce(t.Context()); err != nil {
			t.Fatalf("sweepOnce = %v", err)
		}
	}

	if !slices.Equal(ports.expired, many[len(many)-1:]) {
		t.Fatalf("redacted = %v, want the item after the refusals", ports.expired)
	}
}

// TestHistoryExpirySweepPassesFailingItems proves that items that fail use the bound of a
// run and do not stop the items after them.
func TestHistoryExpirySweepPassesFailingItems(t *testing.T) {
	t.Parallel()

	sweeper, ports := newFakeExpiry(2, []string{"a1", "a2", "a3"}, nil)
	ports.fail["a1"], ports.fail["a2"] = errReadFailed, errReadFailed

	for _, want := range [][]string{{"a1", "a2"}, {"a1", "a2", "a3"}, {"a1", "a2", "a3", "a1", "a2"}} {
		if _, err := sweeper.sweepOnce(t.Context()); err != nil || !slices.Equal(ports.tries, want) {
			t.Fatalf("tries = %v, %v, want %v", ports.tries, err, want)
		}
	}

	if !slices.Equal(ports.expired, []string{"a3"}) {
		t.Fatalf("redacted = %v, want a3", ports.expired)
	}
}

// TestHistoryExpirySweepReachesTheLogs proves that plans that fail or that refuse the
// principal in every run never stop the logs of their namespace.
func TestHistoryExpirySweepReachesTheLogs(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		err       error
		plans     int
		maxPerRun int
	}{
		"the plans use the bound":              {errReadFailed, 4, 4},
		"the plans use the bound two times":    {errReadFailed, 8, 4},
		"the plans use the bound of all runs":  {errReadFailed, 60, 4},
		"many units refuse":                    {identity.ErrDenied, 120, 100},
		"the plans use the number of refusals": {identity.ErrDenied, historyExpiryMaxDenied, 100},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			plans := make([]string, 0, tt.plans)
			for i := range tt.plans {
				plans = append(plans, fmt.Sprintf("a%02d", i))
			}

			checkReachesTheLogs(t, tt.maxPerRun, plans, tt.err)
		})
	}
}

// checkReachesTheLogs checks that eight runs over plans and the log l1, which all end
// with the error failure, redact the log l2.
func checkReachesTheLogs(t *testing.T, maxPerRun int, plans []string, failure error) {
	t.Helper()

	sweeper, ports := newFakeExpiry(maxPerRun, plans, nil)
	for _, id := range append(plans, "l1") {
		ports.fail[id] = failure
	}

	for _, id := range []string{"l1", "l2"} {
		ports.logs = append(ports.logs, jobexpiry.Item{ID: id, ExpiresMs: 1})
		ports.ends[id], ports.units[id] = fakeExpiryClock(), "unt-"+id
	}

	for range 8 {
		if _, err := sweeper.sweepOnce(t.Context()); err != nil {
			t.Fatalf("sweepOnce = %v", err)
		}
	}

	if !slices.Equal(ports.expired, []string{"l2"}) {
		t.Fatalf("redacted = %v, want the log l2", ports.expired)
	}
}

// TestHistoryExpirySweepReportsAFailedRun proves that a run that cannot list the
// namespaces, or that is canceled, is a failed attempt of its operation.
func TestHistoryExpirySweepReportsAFailedRun(t *testing.T) {
	t.Parallel()

	sweeper, _ := newFakeExpiry(2, []string{"a1"}, nil)

	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := sweeper.sweepOnce(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("sweepOnce of a canceled run = %v, want the cancel", err)
	}

	sweeper.namespaces = fakeSweepNamespaces{list: nil, err: errReadFailed}

	if _, err := sweeper.sweepOnce(t.Context()); !errors.Is(err, errReadFailed) {
		t.Fatalf("sweepOnce with no list = %v, want its error", err)
	}
}
