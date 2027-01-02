package job_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/blob/blobfault"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Keys of the cases: job-1 in the namespace sweepNS.
const (
	sweepNS    = namespace.ID("ns-sweep")
	sweepJob   = job.ID("job-1")
	chunkKey   = "job/job-1/log/jlv-1/00000003-jla-abc"
	planPart   = "job/job-1/plan/pln-1/plan-display"
	sweepAhead = blob.UnnamedGracePeriod + time.Minute
)

// leaseNow is the fixed clock of the lease guard in the tests.
func leaseNow() time.Time {
	return time.Date(2026, time.October, 9, 12, 0, 0, 0, time.UTC)
}

func TestParseArtifactKey(t *testing.T) {
	t.Parallel()

	good := []struct {
		rel  string
		want job.ArtifactKey
	}{
		{chunkKey, job.ArtifactKey{Plan: "", Kind: "", Version: "jlv-1", Seq: 3}},
		{planPart, job.ArtifactKey{Plan: "pln-1", Kind: job.OutputPlanDisplay, Version: "", Seq: 0}},
		{
			"job/job-1/plan/pln-1/plan-apply",
			job.ArtifactKey{Plan: "pln-1", Kind: job.OutputPlanApply, Version: "", Seq: 0},
		},
	}

	for _, tc := range good {
		got, err := job.ParseArtifactKey(sweepJob, tc.rel)
		if err != nil || got != tc.want {
			t.Errorf("ParseArtifactKey(%q) = %+v, %v; want %+v", tc.rel, got, err, tc.want)
		}
	}

	hostile := []string{
		"",
		"job/job-2/log/jlv-1/00000003-jla-abc",
		"job/job-1/log/jlv-1/3-jla-abc",
		"job/job-1/log/jlv-1/00000003",
		"job/job-1/log/jlv-1/00000003-other",
		"job/job-1/log/../00000003-jla-abc",
		"job/job-1/log/jlv-1/00000003-jla-abc/x",
		"job/job-1/plan/pln-1/plan-other",
		"job/job-1/plan/other-1/plan-display",
		"job/job-1/plan/pln-1/../plan-display",
		"job/job-1/other/pln-1/plan-display",
		"namespaces/ns-sweep/job/job-1/plan/pln-1/plan-display",
		"job/job-1/plan/PLN-1/plan-display",
		"job/job-1/log/jlv-1/-0000003-jla-abc",
		"job/job-1/log/jlv-1/99999999-jla-abc",
		"job/job-1/log/jlv-1\n/00000003-jla-abc",
	}

	for _, rel := range hostile {
		if got, err := job.ParseArtifactKey(sweepJob, rel); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("ParseArtifactKey(%q) = %+v, %v; want ErrInvalid", rel, got, err)
		}
	}
}

// TestDeleteJobBlobRefusesOtherKeys sends hostile keys to the delete, as if
// the sweep had failed to parse them: the delete refuses each one itself and
// deletes nothing.
func TestDeleteJobBlobRefusesOtherKeys(t *testing.T) {
	t.Parallel()

	b, store, _ := newArtifactBlobs(t)

	victim := blob.Key("namespaces/" + sweepNS.String() + "/job/job-2/plan/pln-1/plan-display")
	if err := store.Put(t.Context(), victim, strings.NewReader("x")); err != nil {
		t.Fatalf("Put = %v", err)
	}

	for _, rel := range []string{
		"job/job-2/plan/pln-1/plan-display", "../job/job-2/plan/pln-1/plan-display", "job/job-1/other", "",
		"job/job-1/plan/pln-1/../../job-2/plan/pln-1/plan-display",
	} {
		if err := b.DeleteJobBlob(t.Context(), sweepNS, sweepJob, rel); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("DeleteJobBlob(%q) = %v, want ErrInvalid", rel, err)
		}
	}

	if got := store.Calls("Delete"); got != 0 {
		t.Fatalf("store got %d deletes, want 0", got)
	}

	if _, err := store.Get(t.Context(), victim); err != nil {
		t.Fatalf("the blob of another job is gone: %v", err)
	}
}

// strayStore answers each list with one key outside the directory that the
// list names, as a broken store could.
type strayStore struct {
	blob.Store
}

func (s strayStore) ListPage(context.Context, blob.PageRequest) (blob.Page, error) {
	return blob.Page{Objects: []blob.Object{{
		ModifiedAt: time.Now().Add(-time.Hour * 24), Key: blob.Key("namespaces/" + sweepNS.String() + "/job/job-2/x"),
	}}, Next: ""}, nil
}

// TestWalkJobRefusesAStrayKey shows that a key outside the directory of the
// job stops the walk with ErrOutOfScope, before the sweep sees it.
func TestWalkJobRefusesAStrayKey(t *testing.T) {
	t.Parallel()

	_, store, refusals := newArtifactBlobs(t)

	b, err := job.NewArtifactBlobs(strayStore{Store: store}, refusals)
	if err != nil {
		t.Fatalf("NewArtifactBlobs = %v", err)
	}

	seen := 0

	err = b.WalkJob(t.Context(), sweepNS, sweepJob, func(page []job.ArtifactBlob) error {
		seen += len(page)

		return nil
	})
	if !errors.Is(err, blob.ErrOutOfScope) || seen != 0 {
		t.Fatalf("WalkJob = %v after %d blobs, want ErrOutOfScope and none", err, seen)
	}

	if refusals.n.Load() != 1 {
		t.Fatalf("refusals = %d, want 1", refusals.n.Load())
	}

	for _, id := range []job.ID{"", "job-1/../job-2", "other-1"} {
		if err := b.WalkJob(t.Context(), sweepNS, id, func([]job.ArtifactBlob) error { return nil }); !errors.Is(err,
			job.ErrInvalid) {
			t.Errorf("WalkJob(%q) = %v, want ErrInvalid", id, err)
		}
	}
}

// errNamesRead is the failure of a read of the names in the cases.
var errNamesRead = errors.New("read of the names failed")

// sweepNames is an ArtifactKeyStore with fixed names or a fixed error.
type sweepNames struct {
	names job.ArtifactNames
	err   error
}

func (s sweepNames) ArtifactNames(context.Context, namespace.Name, job.ID) (job.ArtifactNames, error) {
	return s.names, s.err
}

// ArtifactSweepCursor reads no place, so each walk starts at the newest job.
func (sweepNames) ArtifactSweepCursor(context.Context) (job.ID, error) {
	return "", nil
}

// SetArtifactSweepCursor keeps no place.
func (sweepNames) SetArtifactSweepCursor(context.Context, job.ID) error {
	return nil
}

// storedPlanNames returns the names of a job with the stored plan pln-1,
// which names both parts, and no chunk.
func storedPlanNames() job.ArtifactNames {
	const id = "pln-1"

	return job.ArtifactNames{
		Plans:     []string{id},
		Parts:     map[string][]job.OutputKind{id: {job.OutputPlanDisplay, job.OutputPlanApply}},
		ChunkKeys: nil,
	}
}

// noOperation returns an operation with no field set.
func noOperation() durable.Operation {
	return durable.Operation{
		ID:               "",
		Key:              "",
		Kind:             "",
		Version:          0,
		Input:            nil,
		State:            "",
		Steps:            nil,
		Attempt:          0,
		Failures:         0,
		Expiries:         0,
		LivingExpiries:   0,
		DeadlineReleases: 0,
		LastError:        "",
		Claim:            durable.Claim{Operation: "", Owner: "", Token: 0, ExpiresAt: time.Time{}},
		CancelRequested:  false,
		NotBefore:        time.Time{},
		CreatedAt:        time.Time{},
		UpdatedAt:        time.Time{},
	}
}

// sweepOps is the PhaseOperations of the cases: it answers op for the operation
// id, durable.ErrNotFound for any other, or err when it is set.
type sweepOps struct {
	id  durable.ID
	op  durable.Operation
	err error
}

func (o sweepOps) Get(_ context.Context, id durable.ID) (durable.Operation, error) {
	switch {
	case o.err != nil:
		return durable.Operation{}, o.err
	case id == o.id:
		return o.op, nil
	default:
		return durable.Operation{}, durable.ErrNotFound
	}
}

// sweepNamespaces reads every namespace as sweepNS.
type sweepNamespaces struct{}

func (sweepNamespaces) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{
		ID: sweepNS, CreatedAt: time.Time{}, Name: name, PrimaryInstallation: "", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}, nil
}

// listedJobs is a job store that answers List with one job and records each
// filter it gets. When full is true, each list answers a full page of copies
// of the job, so that a pass runs into the page limit.
type listedJobs struct {
	job.Store

	j       job.Job
	mu      sync.Mutex
	filters []job.Filter
	full    bool
}

func (l *listedJobs) List(_ context.Context, f job.Filter) (job.Page, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.filters = append(l.filters, f)

	if l.full {
		out := job.Page{Jobs: make([]job.Job, f.Limit), Damaged: nil, After: ""}
		for i := range out.Jobs {
			out.Jobs[i] = l.j
		}

		if len(out.Jobs) > 0 {
			out.After = out.Jobs[len(out.Jobs)-1].ID
		}

		return out, nil
	}

	return job.Page{Jobs: []job.Job{l.j}, Damaged: nil, After: ""}, nil
}

type listJobsFunc struct {
	job.Store

	list func(context.Context, job.Filter) (job.Page, error)
}

func (f listJobsFunc) List(ctx context.Context, filter job.Filter) (job.Page, error) {
	return f.list(ctx, filter)
}

type contextAuthorizer struct {
	identity.Authorizer
}

func (contextAuthorizer) Authorize(
	ctx context.Context, _ identity.Principal, _ identity.Action, _ identity.Object,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("authorize: %w", err)
	}

	return nil
}

// sweepSetup is the setup of one sweep case: the names that the rows give,
// how far the clock of the database runs ahead of the clock of the test, how
// far the clock of the instance runs ahead of the database, how far the
// clock of the instance moves on each read, a wrapper of the blob store, the
// job store when a case needs its own, the guard of the blob deletes, and the
// hook of the refused takes.
type sweepSetup struct {
	names    job.ArtifactKeyStore
	ahead    time.Duration
	instance time.Duration
	step     time.Duration
	wrap     func(blob.Store) blob.Store
	jobs     job.Store
	// ops reads the operations. Nil reads none: every claim is gone.
	ops job.PhaseOperations
	// at, when set, is the time of the database and of the instance. The zero
	// time takes the clock of the test, shifted by ahead and instance.
	at time.Time
	// guard builds the guard of the blob deletes. A nil function keeps the
	// default leases of the rig.
	guard func() blobguard.Leases
	// wait receives the reason of each refused take. Nil counts nothing.
	wait blobguard.WaitCounter
	// unstored purges expired recovery files. Nil leaves recovery files alone.
	unstored job.UnstoredRetention
}

// pagedJobs is a job store that holds one job for each of ids, in the order of
// their IDs. Its List honors Limit and After. It answers the live pass only, so
// the pass that uses StateChangedAfter lists nothing.
type pagedJobs struct {
	job.Store

	j   job.Job
	ids []job.ID
	mu  sync.Mutex
}

func (p *pagedJobs) List(_ context.Context, f job.Filter) (job.Page, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !f.StateChangedAfter.IsZero() {
		return job.Page{Jobs: nil, Damaged: nil, After: ""}, nil
	}

	var out job.Page

	for _, id := range p.ids {
		if id <= f.After {
			continue
		}

		if f.Limit > 0 && len(out.Jobs) == f.Limit {
			out.After = out.Jobs[len(out.Jobs)-1].ID

			break
		}

		one := p.j
		one.ID = id
		out.Jobs = append(out.Jobs, one)
	}

	return out, nil
}

// sweepRig is one sweep case: the sweeper, the blob store, the job store, the
// audit entries and the leases of the blob deletes.
type sweepRig struct {
	s      *job.ArtifactSweeper
	store  *blobfault.Store
	jobs   *listedJobs
	audit  *recordedAudit
	leases *blobguardtest.Leases
}

// sweepCase builds a sweeper over a blob store that holds the chunk and the
// plan part, with names and the clocks of the database and of the instance
// ahead by ahead.
func sweepCase(t *testing.T, names job.ArtifactKeyStore, ahead time.Duration) (*job.ArtifactSweeper,
	*blobfault.Store, *listedJobs,
) {
	t.Helper()

	r := newSweepRig(t, sweepSetup{
		names:    names,
		ahead:    ahead,
		instance: 0,
		step:     0,
		wrap:     nil,
		jobs:     nil,
		ops:      nil,
		at:       time.Time{},
		guard:    nil,
		wait:     nil,
		unstored: nil,
	})

	return r.s, r.store, r.jobs
}

// newSweepRig builds the sweep case of setup.
func newSweepRig(t *testing.T, setup sweepSetup) *sweepRig {
	t.Helper()

	return newSweepRigWith(t, setup, principal.Housekeeping(artifactSweepPurpose()), allowAll{})
}

// newSweepRigWith builds the sweep case of setup, with the principal p of the
// sweep decided by authz.
func newSweepRigWith(t *testing.T, setup sweepSetup, p identity.Principal, authz identity.Authorizer) *sweepRig {
	t.Helper()

	_, store, refusals := newArtifactBlobs(t)

	var inner blob.Store = store
	if setup.wrap != nil {
		inner = setup.wrap(store)
	}

	b, err := job.NewArtifactBlobs(inner, refusals)
	if err != nil {
		t.Fatalf("NewArtifactBlobs = %v", err)
	}

	for _, rel := range []string{chunkKey, planPart} {
		if putErr := store.Put(t.Context(), blob.Key(sweepPrefix()+rel), strings.NewReader("x")); putErr != nil {
			t.Fatalf("Put = %v", putErr)
		}
	}

	// reads counts the reads of the instance clock, so a case with a step
	// moves the clock between two reads: the elapsed time of a take then uses
	// the whole window of the delete lease.
	reads := 0
	now := func() time.Time {
		out := time.Now().Add(setup.ahead + setup.instance + time.Duration(reads)*setup.step)
		reads++

		return out
	}

	guardNow := func() time.Time { return time.Now().Add(setup.ahead + setup.instance) }

	var clock blob.DatabaseClock = aheadClock{ahead: setup.ahead}

	if !setup.at.IsZero() {
		// A case with a fixed time injects it as the time of the database, of
		// the instance and of the leases, so it reads no wall clock.
		clock = fixedClock{at: setup.at}
		now = func() time.Time { return setup.at }
		guardNow = func() time.Time { return setup.at }
	}

	leases := blobguardtest.NewLeases(guardNow)

	guard := blobguard.Leases(leases)
	if setup.guard != nil {
		guard = setup.guard()
	}

	r := &sweepRig{
		s: nil, store: store, leases: leases,
		jobs:  &listedJobs{Store: nil, j: sweepJobOf(t), mu: sync.Mutex{}, filters: nil, full: false},
		audit: &recordedAudit{mu: sync.Mutex{}, entries: nil, err: nil, bounded: false},
	}

	var jobStore job.Store = r.jobs
	if setup.jobs != nil {
		jobStore = setup.jobs
	}

	var ops job.PhaseOperations = sweepOps{id: "", op: noOperation(), err: nil}
	if setup.ops != nil {
		ops = setup.ops
	}

	r.s, err = job.NewArtifactSweeper(job.ArtifactSweeperConfig{
		Jobs:         jobStore,
		Names:        setup.names,
		Blobs:        b,
		Namespaces:   sweepNamespaces{},
		Guard:        guard,
		Clock:        clock,
		Operations:   ops,
		Audit:        r.audit,
		Principal:    p,
		Authorizer:   authz,
		Logger:       nil,
		Now:          now,
		OnDeleteWait: setup.wait,
		Unstored:     setup.unstored,
	})
	if err != nil {
		t.Fatalf("NewArtifactSweeper = %v", err)
	}

	return r
}

// fixedClock is a database clock that always answers at.
type fixedClock struct{ at time.Time }

func (c fixedClock) DatabaseNow(context.Context) (time.Time, error) { return c.at, nil }

// aheadClock is a database clock that runs ahead of the clock of the test.
type aheadClock struct{ ahead time.Duration }

func (c aheadClock) DatabaseNow(context.Context) (time.Time, error) {
	return time.Now().Add(c.ahead), nil
}

// recordedAudit is an audit.ServerStore that keeps each entry.
type recordedAudit struct {
	mu      sync.Mutex
	entries []audit.Entry
	// err fails each write, when it is not nil.
	err     error
	bounded bool
}

func (a *recordedAudit) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if err := ctx.Err(); err != nil {
		return audit.Entry{}, fmt.Errorf("append: %w", err)
	}

	if a.err != nil {
		return audit.Entry{}, a.err
	}

	if err := e.Validate(); err != nil {
		return audit.Entry{}, fmt.Errorf("append: %w", err)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	_, a.bounded = ctx.Deadline()
	a.entries = append(a.entries, e)

	return e, nil
}

func (a *recordedAudit) hasDeadline() bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.bounded
}

// only returns the one entry, and fails t when there is not exactly one.
func (a *recordedAudit) only(t *testing.T) audit.Entry {
	t.Helper()

	a.mu.Lock()
	defer a.mu.Unlock()

	if len(a.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(a.entries))
	}

	return a.entries[0]
}

// sweepPrefix is the key prefix of sweepNS.
func sweepPrefix() string { return "namespaces/" + sweepNS.String() + "/" }

// sweepJobOf returns job-1 on a unit of the namespace acme.
func sweepJobOf(t *testing.T) job.Job {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	var j job.Job

	j.ID = sweepJob
	j.Spec.Unit = unit

	return j
}

// TestSweepFailsClosed shows that a failed read of the names, and a job that
// the store cannot find, delete nothing.
func TestSweepFailsClosed(t *testing.T) {
	t.Parallel()

	for _, err := range []error{errNamesRead, job.ErrNotFound} {
		s, store, jobs := sweepCase(
			t,
			sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: err},
			sweepAhead,
		)

		if _, sweepErr := s.SweepJob(t.Context(), &jobs.j); !errors.Is(sweepErr, err) {
			t.Errorf("SweepJob with %v = %v, want it", err, sweepErr)
		}

		requireStored(t, store, chunkKey, planPart)
	}
}

// TestSweepDeletesNothingWhenTheTakeIsRefused shows that a running backup
// keeps every blob: the sweep takes no lease, deletes nothing, and leaves no
// lease behind.
func TestSweepDeletesNothingWhenTheTakeIsRefused(t *testing.T) {
	t.Parallel()

	r := newSweepRig(t, sweepSetup{
		names: sweepNames{names: storedPlanNames(), err: nil},
		ahead: sweepAhead, instance: 0, step: 0, wrap: nil, jobs: nil, ops: nil, at: time.Time{}, guard: nil, wait: nil,
		unstored: nil,
	})
	r.leases.Start(blobguard.Work{Kind: blobguard.Backup, ID: "bkp-1"})

	res, err := r.s.SweepJob(t.Context(), &r.jobs.j)
	if err == nil || res.Deleted != 0 {
		t.Fatalf("SweepJob with a running backup = %+v, %v; want an error and nothing deleted", res, err)
	}

	requireStored(t, r.store, chunkKey)

	if r.leases.Takes() == 0 {
		t.Fatal("the sweep took no lease while a backup runs, want a refused take")
	}

	if live, liveErr := r.leases.LiveLeases(t.Context()); liveErr != nil || live != 0 {
		t.Fatalf("live leases = %d, %v; want none", live, liveErr)
	}
}

// TestSweepCountsRefusedTakes proves that each refused take of the sweep
// counts once with its reason: the running work, the missing guard and the
// failed take. A canceled context counts nothing.
func TestSweepCountsRefusedTakes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		reason blobguard.WaitReason
		guard  func() blobguard.Leases
	}{
		{name: "a backup", reason: blobguard.WaitBackup, guard: func() blobguard.Leases {
			g := blobguardtest.NewLeases(leaseNow)
			g.Start(blobguard.Work{Kind: blobguard.Backup, ID: "bkp-1"})

			return g
		}},
		{name: "a restore", reason: blobguard.WaitRestore, guard: func() blobguard.Leases {
			g := blobguardtest.NewLeases(leaseNow)
			g.Start(blobguard.Work{Kind: blobguard.Restore, ID: "rst-1"})

			return g
		}},
		// The sweep refuses a nil guard, so the fake answers the error of a
		// deleter that has no guard.
		{name: "no guard", reason: blobguard.WaitNoGuard, guard: func() blobguard.Leases {
			g := blobguardtest.NewLeases(leaseNow)
			g.Fail(blobguard.ErrNoWatch)

			return g
		}},
		{name: "a failed take", reason: blobguard.WaitGuardError, guard: func() blobguard.Leases {
			g := blobguardtest.NewLeases(leaseNow)
			g.Fail(errNamesRead)

			return g
		}},
		{name: "a canceled context", reason: "", guard: func() blobguard.Leases {
			g := blobguardtest.NewLeases(leaseNow)
			g.Fail(context.Canceled)

			return g
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got []blobguard.WaitReason

			r := newSweepRig(t, sweepSetup{
				names: sweepNames{
					names: job.ArtifactNames{Plans: []string{"pln-1"}, Parts: nil, ChunkKeys: nil},
					err:   nil,
				},
				ahead:    sweepAhead,
				instance: 0,
				step:     0,
				wrap:     nil,
				jobs:     nil,
				ops:      nil,
				at:       time.Time{},
				guard:    tc.guard,
				wait:     func(reason blobguard.WaitReason) { got = append(got, reason) },
				unstored: nil,
			})

			if _, err := r.s.SweepJob(t.Context(), &r.jobs.j); err == nil {
				t.Fatal("SweepJob with a refused take: want an error")
			}

			want := []blobguard.WaitReason(nil)
			if tc.reason != "" {
				want = []blobguard.WaitReason{tc.reason}
			}

			if !slices.Equal(got, want) {
				t.Fatalf("counted reasons = %v, want %v", got, want)
			}
		})
	}
}

// TestSweepReleasesTheDeleteLease shows that a delete takes a lease and
// releases it: the blob goes, and no lease is live after the run.
func TestSweepReleasesTheDeleteLease(t *testing.T) {
	t.Parallel()

	r := newSweepRig(t, sweepSetup{
		names: sweepNames{names: storedPlanNames(), err: nil},
		ahead: sweepAhead, instance: 0, step: 0, wrap: nil, jobs: nil, ops: nil, at: time.Time{}, guard: nil, wait: nil,
		unstored: nil,
	})

	res, err := r.s.SweepJob(t.Context(), &r.jobs.j)
	if err != nil || res.Deleted != 1 {
		t.Fatalf("SweepJob = %+v, %v; want one deleted blob", res, err)
	}

	if r.leases.Takes() == 0 {
		t.Fatal("the delete took no lease, want one take for each delete")
	}

	if live, liveErr := r.leases.LiveLeases(t.Context()); liveErr != nil || live != 0 {
		t.Fatalf("live leases after the delete = %d, %v; want none", live, liveErr)
	}
}

// TestSweepKeepsNamedAndYoungBlobs shows the rule of the sweep on one job: a
// young blob stays, a named blob stays, and an old blob that no row names
// goes.
func TestSweepKeepsNamedAndYoungBlobs(t *testing.T) {
	t.Parallel()

	named := sweepNames{names: storedPlanNames(), err: nil}

	s, store, jobs := sweepCase(t, named, 0)
	if res, err := s.SweepJob(t.Context(), &jobs.j); err != nil || res.Deleted != 0 {
		t.Fatalf("young sweep = %+v, %v; want nothing deleted", res, err)
	}

	requireStored(t, store, chunkKey, planPart)

	s, store, jobs = sweepCase(t, named, sweepAhead)
	if res, err := s.SweepJob(t.Context(), &jobs.j); err != nil || res.Deleted != 1 {
		t.Fatalf("old sweep = %+v, %v; want 1 deleted", res, err)
	}

	requireStored(t, store, planPart)

	if _, err := store.Get(t.Context(), blob.Key(sweepPrefix()+chunkKey)); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("Get of the unnamed chunk = %v, want ErrNotFound", err)
	}
}

// TestSweepPasses shows the three passes of a run: the jobs that have not
// ended, then the jobs whose state changed in the window, then the walk of all
// jobs from the stored place.
func TestSweepPasses(t *testing.T) {
	t.Parallel()

	s, _, jobs := sweepCase(
		t,
		sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: nil},
		0,
	)

	if _, err := s.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep = %v", err)
	}

	if len(jobs.filters) != 3 {
		t.Fatalf("Sweep made %d lists, want 3", len(jobs.filters))
	}

	live := jobs.filters[0]
	for _, st := range live.States {
		if st.Terminal() {
			t.Errorf("the first pass lists the end state %s", st)
		}
	}

	if len(live.States) == 0 || !live.StateChangedAfter.IsZero() {
		t.Errorf("first pass = %+v, want the live states and no time", live)
	}

	window := jobs.filters[1]
	if len(window.States) != 0 || window.StateChangedAfter.IsZero() ||
		time.Since(window.StateChangedAfter) < job.ArtifactSweepWindow-time.Minute {
		t.Errorf("second pass = %+v, want every state changed in the window", window)
	}

	requireWalkFilter(t, jobs.filters[2])
}

// requireWalkFilter checks that the filter of the walk selects every job from
// the newest.
func requireWalkFilter(t *testing.T, walk job.Filter) {
	t.Helper()

	if len(walk.States) != 0 || !walk.StateChangedAfter.IsZero() || walk.After != "" {
		t.Errorf("walk = %+v, want every job from the newest", walk)
	}
}

func TestNewArtifactSweeperNeedsItsPorts(t *testing.T) {
	t.Parallel()

	b, _, _ := newArtifactBlobs(t)
	full := job.ArtifactSweeperConfig{
		Jobs:         &listedJobs{Store: nil, j: sweepJobOf(t), mu: sync.Mutex{}, filters: nil, full: false},
		Names:        sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: nil},
		Blobs:        b,
		Namespaces:   sweepNamespaces{},
		Guard:        blobguardtest.NewLeases(leaseNow),
		Clock:        aheadClock{ahead: 0},
		Operations:   sweepOps{id: "", op: noOperation(), err: nil},
		Audit:        &recordedAudit{mu: sync.Mutex{}, entries: nil, err: nil, bounded: false},
		Principal:    principal.Housekeeping(artifactSweepPurpose()),
		Authorizer:   allowAll{},
		Logger:       nil,
		Now:          nil,
		OnDeleteWait: nil,
		Unstored:     nil,
	}

	for name, edit := range map[string]func(c *job.ArtifactSweeperConfig){
		"jobs":       func(c *job.ArtifactSweeperConfig) { c.Jobs = nil },
		"names":      func(c *job.ArtifactSweeperConfig) { c.Names = nil },
		"blobs":      func(c *job.ArtifactSweeperConfig) { c.Blobs = nil },
		"namespaces": func(c *job.ArtifactSweeperConfig) { c.Namespaces = nil },
		"guard":      func(c *job.ArtifactSweeperConfig) { c.Guard = nil },
		"clock":      func(c *job.ArtifactSweeperConfig) { c.Clock = nil },
		"operations": func(c *job.ArtifactSweeperConfig) { c.Operations = nil },
		"audit":      func(c *job.ArtifactSweeperConfig) { c.Audit = nil },
		"principal":  func(c *job.ArtifactSweeperConfig) { c.Principal.Subject = "" },
		"authorizer": func(c *job.ArtifactSweeperConfig) { c.Authorizer = nil },
	} {
		cfg := full
		edit(&cfg)

		if _, err := job.NewArtifactSweeper(cfg); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("NewArtifactSweeper with no %s = %v, want ErrInvalid", name, err)
		}
	}
}

// requireStored checks that each key, relative to sweepNS, is stored.
func requireStored(t *testing.T, store blob.Store, rels ...string) {
	t.Helper()

	for _, rel := range rels {
		if _, err := store.Get(t.Context(), blob.Key(sweepPrefix()+rel)); err != nil {
			t.Errorf("Get(%q) = %v, want it stored", rel, err)
		}
	}
}

// TestSweepRecordsItsRun shows that a run lists the keys that it deleted in
// its result, and appends one audit entry with its counts and its reason.
func TestSweepRecordsItsRun(t *testing.T) {
	t.Parallel()

	named := sweepNames{names: storedPlanNames(), err: nil}
	r := newSweepRig(t, sweepSetup{
		names:    named,
		ahead:    sweepAhead,
		instance: 0,
		step:     0,
		wrap:     nil,
		jobs:     nil,
		ops:      nil,
		at:       time.Time{},
		guard:    nil,
		wait:     nil,
		unstored: nil,
	})

	res, err := r.s.Sweep(t.Context())
	if err != nil {
		t.Fatalf("Sweep = %v", err)
	}

	// The fake job store lists the job in each of the two passes.
	want := []string{sweepPrefix() + chunkKey}
	if res.Deleted != 1 || !slices.Equal(res.DeletedKeys, want) || res.Truncated || res.Skipped != "" {
		t.Fatalf("Sweep = %+v, want the chunk deleted and listed", res)
	}

	requireSweepEntry(t, r.audit.only(t))
	requireStepOutput(t, &res, want[0])
}

func failedSweepRig(
	t *testing.T, jobs job.Store, names job.ArtifactKeyStore, authz identity.Authorizer,
) *sweepRig {
	t.Helper()

	return newSweepRigWith(t, sweepSetup{
		names:    names,
		ahead:    0,
		instance: 0,
		step:     0,
		wrap:     nil,
		jobs:     jobs,
		ops:      nil,
		at:       time.Now().Add(sweepAhead),
		guard:    nil,
		wait:     nil,
		unstored: nil,
	}, principal.Housekeeping(artifactSweepPurpose()), authz)
}

func emptySweepNames() sweepNames {
	return sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: nil}
}

func requireSweepFailure(t *testing.T, r *sweepRig) {
	t.Helper()

	e := r.audit.only(t)
	if e.Outcome != audit.OutcomeFailure {
		t.Errorf("audit outcome = %s, want %s", e.Outcome, audit.OutcomeFailure)
	}
}

func requireDetachedSweepFailure(t *testing.T, r *sweepRig) {
	t.Helper()

	requireSweepFailure(t, r)
	if !r.audit.hasDeadline() {
		t.Error("audit write has no deadline")
	}
}

func TestSweepRecordsListFailure(t *testing.T) {
	t.Parallel()

	jobs := listJobsFunc{Store: nil, list: func(context.Context, job.Filter) (job.Page, error) {
		return job.Page{Jobs: nil, Damaged: nil, After: ""}, errNamesRead
	}}
	r := failedSweepRig(t, jobs, emptySweepNames(), allowAll{})

	if _, err := r.s.Sweep(t.Context()); !errors.Is(err, errNamesRead) {
		t.Fatalf("Sweep error = %v, want %v", err, errNamesRead)
	}

	requireSweepFailure(t, r)
}

func TestSweepRecordsJobFailure(t *testing.T) {
	t.Parallel()

	broken := sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: errNamesRead}
	r := failedSweepRig(t, nil, broken, allowAll{})

	if _, err := r.s.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep error = %v, want the run to finish after the job error", err)
	}

	requireSweepFailure(t, r)
}

func TestSweepRecordsCanceledRun(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	jobs := listJobsFunc{Store: nil, list: func(ctx context.Context, _ job.Filter) (job.Page, error) {
		cancel()

		return job.Page{Jobs: nil, Damaged: nil, After: ""}, ctx.Err()
	}}
	r := failedSweepRig(t, jobs, emptySweepNames(), allowAll{})

	if _, err := r.s.Sweep(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Sweep error = %v, want context canceled", err)
	}

	requireDetachedSweepFailure(t, r)
}

func TestSweepRecordsCanceledBeforeGrant(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	r := failedSweepRig(t, nil, emptySweepNames(), contextAuthorizer{Authorizer: nil})

	res, err := r.s.Sweep(ctx)
	if !errors.Is(err, context.Canceled) || res.Skipped != context.Canceled.Error() {
		t.Fatalf("Sweep = %+v, %v, want context canceled", res, err)
	}

	requireDetachedSweepFailure(t, r)
}

// requireSweepEntry checks the audit entry of a run that deleted the chunk.
func requireSweepEntry(t *testing.T, e audit.Entry) {
	t.Helper()

	if e.Action != job.ArtifactSweepAuditAction ||
		e.Namespace != audit.ServerScope ||
		e.Outcome != audit.OutcomeSuccess ||
		!strings.HasPrefix(e.Reason, job.ArtifactSweepReason+": ") ||
		!strings.Contains(e.Reason, "1 blobs deleted") {
		t.Fatalf("audit entry = %+v, want the successful sweep, its reason and its counts", e)
	}

	if strings.Contains(e.Reason, chunkKey) {
		t.Fatalf("audit reason %q names a blob key", e.Reason)
	}
}

// requireStepOutput checks the JSON of the result, the output of the step.
func requireStepOutput(t *testing.T, res *job.ArtifactSweepResult, key string) {
	t.Helper()

	out, err := json.Marshal(res)
	if err != nil || !strings.Contains(string(out), `"deletedKeys":["`+key+`"]`) ||
		!strings.Contains(string(out), `"truncated":false`) {
		t.Fatalf("step output = %s, %v; want the deleted keys and the truncated flag", out, err)
	}
}

// TestSweepDeletesNothingOnClockSkew shows that a run whose instance clock
// differs from the clock of the database by more than the skew deletes
// nothing, and records why.
func TestSweepDeletesNothingOnClockSkew(t *testing.T) {
	t.Parallel()

	nothing := sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: nil}

	for _, skew := range []time.Duration{blob.AttemptSkew + time.Minute, -blob.AttemptSkew - time.Minute} {
		r := newSweepRig(
			t,
			sweepSetup{
				names:    nothing,
				ahead:    sweepAhead,
				instance: skew,
				step:     0,
				wrap:     nil,
				jobs:     nil,
				ops:      nil,
				at:       time.Time{},
				guard:    nil,
				wait:     nil,
				unstored: nil,
			},
		)

		res, err := r.s.Sweep(t.Context())
		if err != nil || res.Deleted != 0 || res.Jobs != 0 || !strings.Contains(res.Skipped, "do not agree") {
			t.Errorf("instance %s off: Sweep = %+v, %v; want nothing swept and the reason", skew, res, err)
		}

		e := r.audit.only(t)
		if e.Outcome != audit.OutcomeFailure ||
			!strings.HasPrefix(e.Reason, "deleted nothing: ") {
			t.Errorf("instance %s off: audit entry = %+v, want failure and the reason that it deleted nothing", skew, e)
		}

		if _, err := r.s.SweepJob(t.Context(), &r.jobs.j); !errors.Is(err, blob.ErrClockSkew) {
			t.Errorf("instance %s off: SweepJob = %v, want ErrClockSkew", skew, err)
		}

		requireStored(t, r.store, chunkKey, planPart)
	}
}

// agedTimes is a blob store whose list reports every object as older than the
// grace period, so a case proves the lease of a delete without moving the
// clock of the database.
type agedTimes struct{ blob.Store }

func (a agedTimes) ListPage(ctx context.Context, req blob.PageRequest) (blob.Page, error) {
	page, err := a.Store.ListPage(ctx, req)
	if err != nil {
		return blob.Page{}, fmt.Errorf("list page: %w", err)
	}

	for i := range page.Objects {
		page.Objects[i].ModifiedAt = page.Objects[i].ModifiedAt.Add(-2 * blob.UnnamedGracePeriod)
	}

	return page, nil
}

// TestSweepDeletesNothingWhenTheLeaseEnded proves that the sweep deletes no
// blob when the context of the delete lease ended before the delete: the
// clock of the instance moves by a lease time on each read, so the take uses
// the whole window of the lease and the context ends at once. The blobs
// stay, and the result reports the failed job.
func TestSweepDeletesNothingWhenTheLeaseEnded(t *testing.T) {
	t.Parallel()

	nothing := sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: nil}
	r := newSweepRig(t, sweepSetup{
		names:    nothing,
		ahead:    0,
		instance: 0,
		step:     blobguard.LeaseTTL,
		wrap:     func(s blob.Store) blob.Store { return agedTimes{Store: s} },
		jobs:     nil,
		ops:      nil,
		at:       time.Time{},
		guard:    nil,
		wait:     nil,
		unstored: nil,
	})

	res, err := r.s.Sweep(t.Context())
	if err != nil {
		t.Fatalf("Sweep = %v", err)
	}

	if res.Deleted != 0 || res.Failed == 0 {
		t.Fatalf("Sweep = %+v, want the failed job and no deleted blob", res)
	}

	requireStored(t, r.store, chunkKey, planPart)

	if got := r.store.Calls("Delete"); got != 0 {
		t.Fatalf("store deletes = %d, want 0: the delete stopped before its first attempt", got)
	}
}

// zeroTimes is a blob store whose list gives no modification time.
type zeroTimes struct{ blob.Store }

func (z zeroTimes) ListPage(ctx context.Context, req blob.PageRequest) (blob.Page, error) {
	page, err := z.Store.ListPage(ctx, req)
	if err != nil {
		return blob.Page{}, fmt.Errorf("list page: %w", err)
	}

	for i := range page.Objects {
		page.Objects[i].ModifiedAt = time.Time{}
	}

	return page, nil
}

// TestSweepKeepsABlobWithNoModificationTime shows that a blob with no
// modification time is never old: the sweep keeps it and counts it unknown.
func TestSweepKeepsABlobWithNoModificationTime(t *testing.T) {
	t.Parallel()

	nothing := sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: nil}
	r := newSweepRig(t, sweepSetup{
		names:    nothing,
		ahead:    sweepAhead,
		instance: 0,
		step:     0,
		wrap:     func(s blob.Store) blob.Store { return zeroTimes{Store: s} },
		jobs:     nil,
		ops:      nil,
		at:       time.Time{},
		guard:    nil,
		wait:     nil,
		unstored: nil,
	})

	res, err := r.s.SweepJob(t.Context(), &r.jobs.j)
	if err != nil || res.Deleted != 0 || res.Unknown != 2 {
		t.Fatalf("SweepJob = %+v, %v; want nothing deleted and 2 unknown", res, err)
	}

	requireStored(t, r.store, chunkKey, planPart)
}

// TestSweepCapsOnlyWhenJobsRemain shows that a pass reports the cap only when
// a job is left after its last page, and that the walk then stores the last
// job of its last page as its place. The page size is 200 and the pass reads
// 10 pages, the values of artifactSweepBatch and maxArtifactSweepPages. The
// fake store lists no job for the pass of the window.
func TestSweepCapsOnlyWhenJobsRemain(t *testing.T) {
	t.Parallel()

	const pageCap = 10 * 200

	cases := []struct {
		name       string
		jobs       int
		wantJobs   int
		wantCapped bool
		// wantNext is the place that the walk stores: the last job of its
		// last page when jobs are left after the cap.
		wantNext job.ID
	}{
		{name: "no job", jobs: 0, wantJobs: 0, wantCapped: false, wantNext: ""},
		{name: "one job", jobs: 1, wantJobs: 2, wantCapped: false, wantNext: ""},
		{name: "exact fit", jobs: pageCap, wantJobs: 2 * pageCap, wantCapped: false, wantNext: ""},
		{name: "one more", jobs: pageCap + 1, wantJobs: 2 * pageCap, wantCapped: true, wantNext: "job-01999"},
	}

	for _, tc := range cases {
		ids := make([]job.ID, tc.jobs)
		for i := range ids {
			ids[i] = job.ID(fmt.Sprintf("job-%05d", i))
		}

		store := &pagedJobs{Store: nil, j: sweepJobOf(t), ids: ids, mu: sync.Mutex{}}
		named := sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: nil}
		r := newSweepRig(t, sweepSetup{
			names:    named,
			ahead:    0,
			instance: 0,
			step:     0,
			wrap:     nil,
			jobs:     store,
			ops:      nil,
			at:       time.Time{},
			guard:    nil,
			wait:     nil,
			unstored: nil,
		})

		res, err := r.s.Sweep(t.Context())
		if err != nil {
			t.Fatalf("%s: Sweep = %v", tc.name, err)
		}

		if res.Jobs != tc.wantJobs {
			t.Errorf("%s: swept %d jobs, want %d", tc.name, res.Jobs, tc.wantJobs)
		}

		if res.Capped != tc.wantCapped {
			t.Errorf("%s: Capped = %t, want %t", tc.name, res.Capped, tc.wantCapped)
		}

		if res.WalkNext != tc.wantNext {
			t.Errorf("%s: WalkNext = %q, want %q", tc.name, res.WalkNext, tc.wantNext)
		}
	}
}

// TestSweepReportsACappedPass shows that a pass whose pages are all full
// reports the cap in the result and in the audit reason, and that a short page
// reports neither.
func TestSweepReportsACappedPass(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		full        bool
		wantCapped  bool
		wantFilters int
	}{
		{name: "short page", full: false, wantCapped: false, wantFilters: 3},
		{name: "full pages", full: true, wantCapped: true, wantFilters: 30},
	}

	for _, tc := range cases {
		named := sweepNames{names: job.ArtifactNames{Plans: nil, Parts: nil, ChunkKeys: nil}, err: nil}
		r := newSweepRig(t, sweepSetup{
			names:    named,
			ahead:    0,
			instance: 0,
			step:     0,
			wrap:     nil,
			jobs:     nil,
			ops:      nil,
			at:       time.Time{},
			guard:    nil,
			wait:     nil,
			unstored: nil,
		})
		r.jobs.full = tc.full

		res, err := r.s.Sweep(t.Context())
		if err != nil {
			t.Fatalf("%s: Sweep = %v", tc.name, err)
		}

		if res.Capped != tc.wantCapped {
			t.Errorf("%s: Capped = %t, want %t", tc.name, res.Capped, tc.wantCapped)
		}

		if got := len(r.jobs.filters); got != tc.wantFilters {
			t.Errorf("%s: Sweep made %d lists, want %d", tc.name, got, tc.wantFilters)
		}

		e := r.audit.only(t)
		if strings.Contains(e.Reason, "capped at the page limit") != tc.wantCapped {
			t.Errorf("%s: audit reason = %q, want the cap: %t", tc.name, e.Reason, tc.wantCapped)
		}

		out, err := json.Marshal(&res)
		wantJSON := `"capped":false`
		if tc.wantCapped {
			wantJSON = `"capped":true`
		}

		if err != nil || !strings.Contains(string(out), wantJSON) {
			t.Errorf("%s: step output = %s, %v; want %s", tc.name, out, err, wantJSON)
		}
	}
}
