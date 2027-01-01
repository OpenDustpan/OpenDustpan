package jobs_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc/apidesctest"
	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// runnerLister lists the runners of a slice. A set err fails every list. It
// answers every runner of the slice for any pool, so that a case can show
// that the handler keeps only the runners of the pool of the job.
type runnerLister struct {
	runners []runner.Runner
	err     error
	// listed counts the lists.
	listed *int
}

func (l runnerLister) Runners(_ context.Context, _ string) ([]runner.Runner, error) {
	if l.listed != nil {
		*l.listed++
	}

	if l.err != nil {
		return nil, l.err
	}

	return l.runners, nil
}

// newLabelsHandler is the handler of a job store with a reader of pools and a
// lister of runners.
func newLabelsHandler(t *testing.T, jobs job.Store, runners runner.MemberLister) http.Handler {
	t.Helper()

	namespaces, err := namespace.NewService(
		namespace.Config{Store: fakeNamespaces{}, Now: nil, Installation: "test-region"},
	)
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	pools := poolReader{pools: map[string]runner.Pool{"pool-1": labelsPool()}, err: nil}

	handler, err := jobsapi.NewHandler(jobsapi.Config{
		Idempotency: nil,
		Edits:       nil,
		Decisions:   nil,
		AddressGate: nil,
		Principals:  nil,
		Namespaces:  namespaces,
		Jobs:        jobs,
		Units:       nil,
		Artifacts:   nil, PlanReaders: nil, PlanRevealers: nil,
		Logs:              nil,
		Cursors:           nil,
		Approvers:         gate.ApproverPolicy{Production: false, IsDev: nil},
		Starter:           nil,
		Freezes:           nil,
		Workers:           nil,
		Pools:             pools,
		Runners:           runners,
		Authenticator:     tokenAuthenticator{},
		Authorizer:        newAuthorizer(holdsBoth()...),
		Audit:             newTestAudit(),
		OnAuditFailure:    nil,
		DenialLimiter:     nil,
		Sessions:          nil,
		Logger:            slog.New(slog.DiscardHandler),
		Now:               nil,
		FreshPolicy:       nil,
		Unstored:          nil,
		UnstoredInstaller: nil,
		LastDurable:       nil,
		StateGuard:        nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return apidesctest.CheckStatus(t, handler)
}

// labelsPool is the pool pool-1 of acme.
func labelsPool() runner.Pool {
	return runner.Pool{
		PodCheck: "",
		ID:       "pool-1", Namespace: "acme", Name: "main", Purpose: runner.PurposeJobs, Lease: 0, Concurrency: 0,
		Isolation: nil, GitCredentials: runner.GitCredentials{Mode: "", Helper: ""}, CreatedAt: time.Time{},
		UpdatedAt: time.Time{},
	}
}

// labelledRunner returns a runner of the given pool in ns with labels.
func labelledRunner(id, pool string, ns namespace.Name, labels map[string]string) runner.Runner {
	noKey := runner.Key{Public: nil, CreatedAt: time.Time{}}

	return runner.Runner{
		ID: id, Pool: pool, Namespace: ns, Name: id, Kind: runner.KindMachine, Isolation: runner.IsolationGVisor,
		Labels: labels, Release: runner.Release{Major: 0, Minor: 4, Patch: 0, Pre: ""}, Key: noKey,
		PreviousKey: noKey, RotatedAt: time.Time{}, JoinedWith: "", Draining: false, RetiredAt: time.Time{},
		LastSeenAt: time.Time{}, JoinedAt: time.Time{},
	}
}

// labelWait is the labelWait member of a job document.
type labelWait struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

// labelsAnswer is the part of a job document that this test reads.
type labelsAnswer struct {
	RequiredLabels map[string]string `json:"requiredLabels"`
	MissingLabels  map[string]string `json:"missingLabels"`
	LabelWait      *labelWait        `json:"labelWait"`
}

// TestJobReadMissingLabels proves that the read of a queued job lists each
// required label that no runner of the pool of the job reports, and lists
// none when a runner holds each label. Runners of another pool or of another
// namespace never count, also when the lister gives them.
func TestJobReadMissingLabels(t *testing.T) {
	t.Parallel()

	const (
		prefix     = "job stays queued; no runner reports labels "
		allMissing = prefix + "gpu=yes, region=eu-west"
	)

	required := map[string]string{"region": "eu-west", "gpu": "yes"}

	// own returns one runner of pool-1 in acme with labels.
	own := func(labels map[string]string) []runner.Runner {
		return []runner.Runner{labelledRunner("rnr-1", "pool-1", "acme", labels)}
	}

	tests := []struct {
		name    string
		state   job.State
		runners []runner.Runner
		missing map[string]string
		message string
	}{
		{"no runner", job.StateQueued, nil, required, allMissing},
		{
			"a runner that misses one label", job.StateDispatched, own(map[string]string{"region": "eu-west"}),
			map[string]string{"gpu": "yes"},
			prefix + "gpu=yes",
		},
		{
			"a runner with another value", job.StateQueued, own(map[string]string{"region": "us", "gpu": "yes"}),
			map[string]string{"region": "eu-west"},
			prefix + "region=eu-west",
		},
		{
			"a runner of another pool that holds each label", job.StateQueued,
			[]runner.Runner{labelledRunner("rnr-9", "pool-9", "acme", maps.Clone(required))},
			required, allMissing,
		},
		{
			"a runner of another namespace that holds each label", job.StateQueued,
			[]runner.Runner{labelledRunner("rnr-9", "pool-1", "other", maps.Clone(required))},
			required, allMissing,
		},
		{
			"a runner that holds each label and more", job.StateQueued,
			own(map[string]string{"region": "eu-west", "gpu": "yes", "zone": "b"}), nil, "",
		},
		{"a running job", job.StateRunning, nil, nil, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			j := labelledJob(t, tt.state, required)
			handler := newLabelsHandler(t, newFakeJobs(j), runnerLister{runners: tt.runners, err: nil, listed: nil})
			got := readLabels(t, handler, http.StatusOK)

			if !maps.Equal(got.RequiredLabels, required) {
				t.Errorf("requiredLabels = %v, want %v", got.RequiredLabels, required)
			}

			if !maps.Equal(got.MissingLabels, tt.missing) {
				t.Errorf("missingLabels = %v, want %v", got.MissingLabels, tt.missing)
			}

			checkLabelWait(t, got.LabelWait, tt.message)
		})
	}
}

// labelledJob returns the job testJob in state with the required labels.
func labelledJob(t *testing.T, state job.State, required map[string]string) job.Job {
	t.Helper()

	j := runningJob(t, testJob)
	j.State = state

	spec, err := j.Spec.WithRequiredLabels(required)
	if err != nil {
		t.Fatalf("WithRequiredLabels = %v", err)
	}

	j.Spec = spec

	return j
}

// checkLabelWait checks the labelWait member: none for an empty message, else
// the state queued with the reason.
func checkLabelWait(t *testing.T, got *labelWait, message string) {
	t.Helper()

	if message == "" {
		if got != nil {
			t.Errorf("labelWait = %+v, want none", *got)
		}

		return
	}

	if got == nil || got.State != "queued" || got.Reason != message {
		t.Errorf("labelWait = %+v, want state queued and reason %q", got, message)
	}
}

// TestJobReadMissingLabelsFailClosed proves that a failed list of the runners
// answers 500 and never a document that says no label is missing, and that a
// job with no required labels lists no runner.
func TestJobReadMissingLabelsFailClosed(t *testing.T) {
	t.Parallel()

	j := labelledJob(t, job.StateQueued, map[string]string{"gpu": "yes"})

	handler := newLabelsHandler(t, newFakeJobs(j), runnerLister{runners: nil, err: errStore, listed: nil})
	rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status with a failed list of the runners = %d %s, want 500", rec.Code, rec.Body.String())
	}

	plain := runningJob(t, testJob)
	plain.State = job.StateQueued
	listed := 0

	handler = newLabelsHandler(t, newFakeJobs(plain), runnerLister{runners: nil, err: errStore, listed: &listed})
	got := readLabels(t, handler, http.StatusOK)

	if got.MissingLabels != nil || got.LabelWait != nil || listed != 0 {
		t.Fatalf("job with no required labels = missing %v, wait %v, %d lists; want none", got.MissingLabels,
			got.LabelWait, listed)
	}
}

// readLabels reads the job testJob of acme and decodes the label members.
func readLabels(t *testing.T, handler http.Handler, want int) labelsAnswer {
	t.Helper()

	rec := serve(t, handler, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})
	if rec.Code != want {
		t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body.String(), want)
	}

	var got labelsAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}

	return got
}
