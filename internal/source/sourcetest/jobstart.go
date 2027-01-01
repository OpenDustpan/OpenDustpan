package sourcetest

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// JobStartHarness is one empty database with its job store and its snapshot
// store.
type JobStartHarness struct {
	// Jobs is the harness of the suite of job.Store. FailAudit and AgeJob must be
	// set.
	Jobs jobtest.Harness
	// Starts is the job.StartStore of the database.
	Starts job.StartStore
	// Snapshots is the source.Store of the database.
	Snapshots source.Store
	// Count returns the number of the rows of all snapshots and of all links
	// between a job and a snapshot.
	Count func(t *testing.T) (snapshots, links int)
}

// parallelStarts is the number of the starts at the same time.
const parallelStarts = 6

// listLimit is above the number of the fetches of each case.
const listLimit = 100

// The location of the requests of the suites.
const (
	gitConnection = "github"
	gitRepository = "acme/infra"
	gitBranch     = "main"
)

// RunJobStart runs the conformance suite of job.StartStore.
func RunJobStart(t *testing.T, newHarness func(t *testing.T) JobStartHarness) {
	t.Helper()

	for _, tc := range []struct {
		test func(t *testing.T, w *startWorld)
		name string
	}{
		{testStartNew, "a start makes the job, the snapshot, the link and one fetch"},
		{testStartShared, "a second job on the commit shares the snapshot and its fetch"},
		{testStartReplay, "a retry after the branch moved gives the first job and no fetch"},
		{testStartReplayPinned, "a key with another named commit conflicts and leaves nothing"},
		{testStartConcurrent, "starts at the same time with one key and two commits give one job"},
		{testStartConcurrentShared, "jobs at the same time on one commit share one fetch"},
		{testStartRollsBack, "a start that fails at its end leaves nothing"},
		{testStartBusy, "a dispatch on a busy unit leaves nothing"},
		{testStartFenced, "a stale fence leaves nothing"},
		{testStartInvalid, "a location that has no fetch leaves nothing"},
		{testStartKeepsSource, "the store keeps how the server got the commit"},
		{testReplanKeepsSource, "a plan that runs again uses the snapshot of the start"},
		{testJobOfKey, "the key of a job finds it until the key expires"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.test(t, newStartWorld(t, newHarness(t)))
		})
	}
}

// startWorld is a harness with the namespace acme and one unit.
type startWorld struct {
	h     JobStartHarness
	unit  identity.Object
	fence namespace.Fence
}

func newStartWorld(t *testing.T, h JobStartHarness) *startWorld {
	t.Helper()

	fence, err := h.Jobs.Domain.CreateNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	unit, err := h.Jobs.Domain.CreateUnit(t.Context(), fence, "opentofu", "network")
	if err != nil {
		t.Fatalf("CreateUnit: %v", err)
	}

	return &startWorld{h: h, unit: unit, fence: fence}
}

// newJob returns a queued plan job whose commit the server resolved from main.
func (w *startWorld) newJob(t *testing.T, commit, key string) *job.Job {
	t.Helper()

	spec := job.Spec{
		Unit: w.unit, Operation: job.OperationPlan, Purpose: job.PurposeNone, Executor: job.ExecutorRunner,
		Location: job.Location{
			Connection: gitConnection, Repository: gitRepository, Ref: gitBranch, Directory: "", Revision: commit,
		},
		LocationSource: job.LocationSourceRequest, Steps: nil, Pool: "rpl-default", Profiles: nil, Edits: nil,
		Delivery: "", Defaulted: nil, RefProtected: false,
	}

	spec, err := spec.WithRevisionSource(job.RevisionBranch)
	if err != nil {
		t.Fatalf("WithRevisionSource: %v", err)
	}

	phases := make([]job.Phase, 1)
	phases[0].Kind = job.PhasePlan

	return &job.Job{
		ID: job.ID(
			ident.NewID(job.IDPrefix),
		),
		NamespaceID:      "",
		Spec:             spec,
		State:            job.StateQueued,
		Wait:             job.WaitNone,
		WaitsFor:         "",
		Reason:           "",
		Phases:           phases,
		Current:          0,
		StartedBy:        "al",
		StartedByID:      "",
		StartedWith:      "",
		Source:           job.SourceAPI,
		Agent:            "",
		AgentMode:        "",
		BreakGlass:       nil,
		Trigger:          nil,
		Delivery:         nil,
		Closed:           nil,
		Verification:     job.VerificationNone,
		VerificationNote: nil, Restored: nil,
		IdempotencyKey: key,
		RequestHash:    "r1:one",
		Version:        0,
		CreatedAt:      time.Time{},
		UpdatedAt:      time.Time{},
		StateChangedAt: time.Time{},
		Intent:         nil,
		Cleanup:        nil,
		NoPush:         nil,
	}
}

func (w *startWorld) entry() audit.Entry {
	return audit.Entry{
		At: time.Now().UTC(), Namespace: w.unit.Namespace(), Subject: "al", IDPSubject: "", TokenID: "",
		Action: string(job.ActionUnitRunPlan), Object: w.unit.String(), Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}
}

func dispatchOf(j *job.Job) *durable.StartRequest {
	return &durable.StartRequest{
		Key: job.PhaseKey(j.ID, j.Current), Kind: job.RunnerKind(j.Spec.Pool), Version: 1, Input: nil,
	}
}

func (w *startWorld) start(t *testing.T, j *job.Job, d *durable.StartRequest) (job.Job, bool, error) {
	t.Helper()

	return w.h.Starts.CreateWithSource(t.Context(), w.write(j, d))
}

func (w *startWorld) write(j *job.Job, d *durable.StartRequest) *job.SourceWrite {
	return &job.SourceWrite{Job: j, Dispatch: d, Filter: noFilter(), Fence: w.fence, Entries: []audit.Entry{w.entry()}}
}

func (w *startWorld) mustStart(t *testing.T, j *job.Job) job.Job {
	t.Helper()

	stored, created, err := w.start(t, j, nil)
	if err != nil || !created {
		t.Fatalf("CreateWithSource = created %v, error %v; want a new job", created, err)
	}

	return stored
}

func noFilter() portsource.Filter {
	return portsource.Filter{Submodules: nil, LargeFiles: nil, FailOnDenied: false, ProtectedBranches: nil}
}

// fetches returns the operations of the kind source.KindFetch.
func (w *startWorld) fetches(t *testing.T) []durable.Operation {
	t.Helper()

	ops, err := w.h.Jobs.Durable.List(
		t.Context(),
		durable.Filter{Kind: source.KindFetch, States: nil, Limit: listLimit},
	)
	if err != nil {
		t.Fatalf("list the fetches: %v", err)
	}

	return ops
}

// want checks the number of the snapshots, the links and the fetches. want has
// the form "1 snapshots, 1 links, 1 fetches".
func (w *startWorld) want(t *testing.T, want string) {
	t.Helper()

	snapshots, links := w.h.Count(t)

	got := fmt.Sprintf("%d snapshots, %d links, %d fetches", snapshots, links, len(w.fetches(t)))
	if got != want {
		t.Errorf("the database has %s; want %s", got, want)
	}
}

// wantNoJob checks that no job has the ID of j.
func (w *startWorld) wantNoJob(t *testing.T, j *job.Job) {
	t.Helper()

	if _, err := w.h.Jobs.Jobs.Get(t.Context(), j.ID); !errors.Is(err, job.ErrNotFound) {
		t.Errorf("Get(%s) = %v, want ErrNotFound", j.ID, err)
	}
}

func testStartNew(t *testing.T, w *startWorld) {
	t.Helper()

	j := w.newJob(t, commitA, "")

	stored, created, err := w.start(t, j, dispatchOf(j))
	if err != nil || !created || stored.State != job.StateDispatched {
		t.Fatalf("CreateWithSource = %s, created %v, error %v; want a new dispatched job", stored.State, created, err)
	}

	w.want(t, "1 snapshots, 1 links, 1 fetches")

	snapshot, err := w.h.Snapshots.OfJob(t.Context(), "acme", string(j.ID))
	if err != nil {
		t.Fatalf("OfJob: %v", err)
	}

	want := source.Request{
		Namespace: nsAcme, Connection: gitConnection, Repository: gitRepository, Commit: commitA,
		Format: source.FormatSHA1, Filter: noFilter(),
	}
	if r := snapshot.Request; r.Format != want.Format || source.SnapshotKey(&r) != source.SnapshotKey(&want) {
		t.Errorf("the snapshot is for %+v, want the location of the job", r)
	}

	w.checkFetch(t, &snapshot, j.ID)
}

// checkFetch checks the one fetch of the database.
func (w *startWorld) checkFetch(t *testing.T, snapshot *source.Snapshot, id job.ID) {
	t.Helper()

	op := w.fetches(t)[0]
	if op.Key != source.FetchKey(snapshot.ID) || op.Version != source.FetchVersion {
		t.Errorf("the fetch has key %q and version %d", op.Key, op.Version)
	}

	in, err := source.DecodeFetchInput(op.Input)
	if err != nil {
		t.Fatalf("DecodeFetchInput: %v", err)
	}

	if in != (source.FetchInput{NamespaceID: snapshot.NamespaceID, Snapshot: snapshot.ID, Job: string(id)}) {
		t.Errorf("the input of the fetch is %+v", in)
	}
}

func testStartShared(t *testing.T, w *startWorld) {
	t.Helper()

	w.mustStart(t, w.newJob(t, commitA, ""))
	w.mustStart(t, w.newJob(t, commitA, ""))
	w.want(t, "1 snapshots, 2 links, 1 fetches")

	w.mustStart(t, w.newJob(t, commitB, ""))
	w.want(t, "2 snapshots, 3 links, 2 fetches")
}

func testStartReplay(t *testing.T, w *startWorld) {
	t.Helper()

	first := w.mustStart(t, w.newJob(t, commitA, "key"))

	again, created, err := w.start(t, w.newJob(t, commitB, "key"), nil)
	if err != nil || created || again.ID != first.ID || again.Spec.Location.Revision != commitA {
		t.Fatalf("the retry = %s at %s, created %v, error %v; want the first job", again.ID,
			again.Spec.Location.Revision, created, err)
	}

	w.want(t, "1 snapshots, 1 links, 1 fetches")
}

func testStartReplayPinned(t *testing.T, w *startWorld) {
	t.Helper()

	pinned := func(commit string) *job.Job {
		j := w.newJob(t, commit, "key")

		spec, err := j.Spec.WithRevisionSource(job.RevisionRequest)
		if err != nil {
			t.Fatalf("WithRevisionSource: %v", err)
		}

		j.Spec = spec

		return j
	}

	w.mustStart(t, pinned(commitA))

	other := pinned(commitB)
	if _, _, err := w.start(t, other, nil); !errors.Is(err, job.ErrKeyConflict) {
		t.Errorf("another named commit = %v, want ErrKeyConflict", err)
	}

	// A resolved commit is not the commit that the first request named.
	resolved := w.newJob(t, commitA, "key")
	if _, _, err := w.start(t, resolved, nil); !errors.Is(err, job.ErrKeyConflict) {
		t.Errorf("a resolved commit = %v, want ErrKeyConflict", err)
	}

	w.want(t, "1 snapshots, 1 links, 1 fetches")
	w.wantNoJob(t, other)
}

// parallel starts each job at the same time, and returns the IDs of the answers.
func (w *startWorld) parallel(t *testing.T, jobs []*job.Job) []job.ID {
	t.Helper()

	var wg sync.WaitGroup

	ids := make([]job.ID, len(jobs))
	errs := make([]error, len(jobs))

	for i, j := range jobs {
		wg.Go(func() {
			stored, _, err := w.h.Starts.CreateWithSource(t.Context(), w.write(j, nil))
			ids[i], errs[i] = stored.ID, err
		})
	}

	wg.Wait()

	if err := errors.Join(errs...); err != nil {
		t.Fatalf("starts at the same time: %v", err)
	}

	slices.Sort(ids)

	return slices.Compact(ids)
}

func testStartConcurrent(t *testing.T, w *startWorld) {
	t.Helper()

	jobs := make([]*job.Job, 0, parallelStarts)
	for range parallelStarts / 2 {
		jobs = append(jobs, w.newJob(t, commitA, "key"), w.newJob(t, commitB, "key"))
	}

	if ids := w.parallel(t, jobs); len(ids) != 1 {
		t.Errorf("the starts gave the jobs %v, want one", ids)
	}

	w.want(t, "1 snapshots, 1 links, 1 fetches")
}

func testStartConcurrentShared(t *testing.T, w *startWorld) {
	t.Helper()

	jobs := make([]*job.Job, 0, parallelStarts)
	for range parallelStarts {
		jobs = append(jobs, w.newJob(t, commitA, ""))
	}

	if ids := w.parallel(t, jobs); len(ids) != len(jobs) {
		t.Errorf("the starts gave %d jobs, want %d", len(ids), len(jobs))
	}

	w.want(t, fmt.Sprintf("1 snapshots, %d links, 1 fetches", len(jobs)))
}

func testStartRollsBack(t *testing.T, w *startWorld) {
	t.Helper()

	// The audit entry is the last write of the transaction.
	w.h.Jobs.FailAudit(t)

	j := w.newJob(t, commitA, "")
	if _, _, err := w.start(t, j, dispatchOf(j)); err == nil {
		t.Fatal("CreateWithSource gave no error for a failed audit entry")
	}

	w.want(t, "0 snapshots, 0 links, 0 fetches")
	w.wantNoJob(t, j)
}

func testStartBusy(t *testing.T, w *startWorld) {
	t.Helper()

	apply := func(commit string) *job.Job {
		j := w.newJob(t, commit, "")
		j.Spec.Operation = job.OperationApply
		j.Phases[0].Kind = job.PhaseApply

		return j
	}

	first := apply(commitA)
	if _, _, err := w.start(t, first, dispatchOf(first)); err != nil {
		t.Fatalf("CreateWithSource: %v", err)
	}

	second := apply(commitB)
	if _, _, err := w.start(t, second, dispatchOf(second)); !errors.Is(err, job.ErrUnitBusy) {
		t.Fatalf("CreateWithSource on a busy unit = %v, want ErrUnitBusy", err)
	}

	w.want(t, "1 snapshots, 1 links, 1 fetches")

	// The service stores the job again with no dispatch.
	second.Wait = job.WaitUnitBusy
	w.mustStart(t, second)
	w.want(t, "2 snapshots, 2 links, 2 fetches")
}

func testStartFenced(t *testing.T, w *startWorld) {
	t.Helper()

	if _, err := w.h.Jobs.Domain.BumpFence(t.Context(), w.fence); err != nil {
		t.Fatalf("BumpFence: %v", err)
	}

	j := w.newJob(t, commitA, "")
	if _, _, err := w.start(t, j, nil); !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("CreateWithSource with a stale fence = %v, want ErrFenced", err)
	}

	w.want(t, "0 snapshots, 0 links, 0 fetches")
	w.wantNoJob(t, j)
}

func testStartInvalid(t *testing.T, w *startWorld) {
	t.Helper()

	for name, change := range map[string]func(*job.Location){
		"no connection":      func(l *job.Location) { l.Connection = "" },
		"no repository":      func(l *job.Location) { l.Repository = "" },
		"no commit":          func(l *job.Location) { l.Revision = "" },
		"a part of a commit": func(l *job.Location) { l.Revision = commitA[:12] },
		"a branch name":      func(l *job.Location) { l.Revision = gitBranch },
		"a hidden character": func(l *job.Location) { l.Repository = "acme/in\u202efra" },
	} {
		j := w.newJob(t, commitA, "")
		change(&j.Spec.Location)

		if _, _, err := w.start(t, j, nil); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("%s: CreateWithSource = %v, want ErrInvalid", name, err)
		}

		w.wantNoJob(t, j)
	}

	w.want(t, "0 snapshots, 0 links, 0 fetches")
}

func testStartKeepsSource(t *testing.T, w *startWorld) {
	t.Helper()

	stored := w.mustStart(t, w.newJob(t, commitA, ""))

	got, err := w.h.Jobs.Jobs.Get(t.Context(), stored.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if from := got.Spec.RevisionSource(); from != job.RevisionBranch || got.Spec.Location.Revision != commitA {
		t.Errorf("the job has commit %q from %q, want %q from a branch", got.Spec.Location.Revision, from, commitA)
	}
}

// testReplanKeepsSource runs the plan phase of an apply job again, as the reconcile
// does after a stale plan. The new plan must read the code that the first plan read,
// and the server must not get the code again.
func testReplanKeepsSource(t *testing.T, w *startWorld) {
	t.Helper()

	j := w.newJob(t, commitA, "")
	j.Spec.Operation = job.OperationApply

	var second job.Phase

	second.Kind = job.PhaseApply
	j.Phases = append(j.Phases, second)

	stored, created, err := w.start(t, j, dispatchOf(j))
	if err != nil || !created {
		t.Fatalf("CreateWithSource = created %v, error %v; want a new job", created, err)
	}

	first := w.completed(t, stored.ID)

	for _, ev := range []job.Event{job.EventClaim, job.EventPhaseDone, job.EventReplan, job.EventDispatch} {
		stored = w.apply(t, &stored, ev)
	}

	if stored.State != job.StateDispatched || stored.Current != 0 {
		t.Fatalf("the job is %s at phase %d, want dispatched at the plan phase", stored.State, stored.Current)
	}

	again, err := w.h.Snapshots.OfJob(t.Context(), "acme", string(stored.ID))
	if err != nil || !again.Ready || !reflect.DeepEqual(again, first) {
		t.Errorf("the second plan has the snapshot %+v, %v; want %+v", again, err, first)
	}

	w.want(t, "1 snapshots, 1 links, 1 fetches")
}

// completed gives the snapshot of the job id a pack and returns it.
func (w *startWorld) completed(t *testing.T, id job.ID) source.Snapshot {
	t.Helper()

	s, err := w.h.Snapshots.OfJob(t.Context(), "acme", string(id))
	if err != nil {
		t.Fatalf("OfJob: %v", err)
	}

	if err = w.h.Snapshots.Complete(t.Context(), s.ID, Pack(), w.fence); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	if s, err = w.h.Snapshots.OfJob(t.Context(), "acme", string(id)); err != nil {
		t.Fatalf("OfJob: %v", err)
	}

	return s
}

// apply applies the event ev to j and returns the job after it.
func (w *startWorld) apply(t *testing.T, j *job.Job, ev job.Event) job.Job {
	t.Helper()

	var c job.Change

	c.Job, c.Version, c.Event = j.ID, j.Version, ev

	if ev == job.EventClaim {
		c.Executor = "runner-one"
	}

	if ev == job.EventDispatch {
		c.Dispatch = dispatchOf(j)
	}

	next, err := w.h.Jobs.Jobs.Apply(t.Context(), c, w.fence, []audit.Entry{w.entry()})
	if err != nil {
		t.Fatalf("Apply(%s): %v", ev, err)
	}

	return next
}

func testJobOfKey(t *testing.T, w *startWorld) {
	t.Helper()

	find := func(ns namespace.Name, key string) (job.Job, bool) {
		j, found, err := w.h.Starts.JobOfKey(t.Context(), ns, key)
		if err != nil {
			t.Fatalf("JobOfKey(%s, %q): %v", ns, key, err)
		}

		return j, found
	}

	// A job with no key is not the job of an empty key.
	w.mustStart(t, w.newJob(t, commitA, ""))

	first := w.mustStart(t, w.newJob(t, commitA, "key"))

	if j, found := find("acme", "key"); !found || j.ID != first.ID || j.RequestHash != first.RequestHash {
		t.Errorf("JobOfKey = %s, %v; want %s", j.ID, found, first.ID)
	}

	for _, tt := range []struct {
		ns  namespace.Name
		key string
	}{{"acme", ""}, {"acme", "other"}, {"other", "key"}} {
		if j, found := find(tt.ns, tt.key); found {
			t.Errorf("JobOfKey(%s, %q) = %s, want no job", tt.ns, tt.key, j.ID)
		}
	}

	w.h.Jobs.AgeJob(t, first.ID, idempotency.MinRetention+time.Millisecond)

	if j, found := find("acme", "key"); found {
		t.Errorf("JobOfKey of an expired key = %s, want no job", j.ID)
	}

	// A find changes nothing: the next start clears the key.
	if got, err := w.h.Jobs.Jobs.Get(t.Context(), first.ID); err != nil || got.IdempotencyKey != "key" {
		t.Errorf("the job has key %q, error %v; want the key", got.IdempotencyKey, err)
	}
}
