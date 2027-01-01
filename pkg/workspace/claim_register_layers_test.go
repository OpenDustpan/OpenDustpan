package workspace_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// countingClaimStore counts the transactions that reach the store. A hostile
// request that a registry guard refuses never reaches it: the count shows
// that the registry layer refused it alone, whatever the store would do.
type countingClaimStore struct {
	workspace.ClaimStore

	transactions atomic.Int32
}

func (s *countingClaimStore) WithClaims(
	ctx context.Context, ws workspace.ID, fence namespace.Fence, fn func(tx workspace.ClaimTx) error,
) error {
	s.transactions.Add(1)

	return s.ClaimStore.WithClaims(ctx, ws, fence, fn)
}

// TestClaimRegistryGuardsRefuseBeforeTheStore sends hostile requests to the
// registry layer. Each guard of the registry refuses its request before the
// store transaction opens, so the store never sees it.
func TestClaimRegistryGuardsRefuseBeforeTheStore(t *testing.T) {
	t.Parallel()

	many := make([]string, workspace.MaxClaimAddresses+1)
	for i := range many {
		many[i] = "aws_instance.n" + strconv.Itoa(i)
	}

	cases := []struct {
		name   string
		manual workspace.ManualLocks
		mutate func(f *claimFixture, req *workspace.RegisterClaimRequest)
		want   error
	}{
		{
			"manual lock that covers the workspace",
			fakeClaimManual{lock: true, err: nil},
			func(*claimFixture, *workspace.RegisterClaimRequest) {}, workspace.ErrClaimLocked,
		},
		{
			"manual lock store that fails",
			fakeClaimManual{lock: false, err: errClaimManualStore},
			func(*claimFixture, *workspace.RegisterClaimRequest) {}, errClaimManualStore,
		},
		{
			"empty set", nil,
			func(_ *claimFixture, r *workspace.RegisterClaimRequest) { r.Addresses = nil },
			workspace.ErrClaimEmptySet,
		},
		{
			"blank addresses", nil,
			func(_ *claimFixture, r *workspace.RegisterClaimRequest) { r.Addresses = []string{" ", ""} },
			workspace.ErrClaimEmptySet,
		},
		{
			"job token with no job", nil,
			func(_ *claimFixture, r *workspace.RegisterClaimRequest) { r.ViaJobToken = true; r.JobID = "" },
			workspace.ErrClaimInvalid,
		},
		{
			"replace", nil,
			func(_ *claimFixture, r *workspace.RegisterClaimRequest) { r.Replace = true },
			workspace.ErrClaimReplace,
		},
		{
			"oversize address list", nil,
			func(_ *claimFixture, r *workspace.RegisterClaimRequest) { r.Addresses = many },
			workspace.ErrClaimTooLarge,
		},
		{
			"address too long", nil,
			func(_ *claimFixture, r *workspace.RegisterClaimRequest) {
				r.Addresses = []string{strings.Repeat("a", workspace.MaxClaimAddressLength+1)}
			},
			workspace.ErrClaimTooLarge,
		},
		{
			"unknown base", nil,
			func(_ *claimFixture, r *workspace.RegisterClaimRequest) { r.Base = "sv-missing" },
			workspace.ErrClaimBadBase,
		},
		{
			"unknown workspace", nil,
			func(_ *claimFixture, r *workspace.RegisterClaimRequest) { r.WorkspaceID = "ws-missing" },
			workspace.ErrClaimNotFound,
		},
		{
			"fence of another namespace", nil,
			func(f *claimFixture, _ *workspace.RegisterClaimRequest) {
				f.fence = namespace.Fence{Namespace: "elsewhere", FailoverVersion: f.fence.FailoverVersion}
			},
			namespace.ErrFenced,
		},
		{
			"locked workspace", nil,
			func(f *claimFixture, _ *workspace.RegisterClaimRequest) {
				w := f.workspaces.spaces[f.ws]
				w.Lock = workspace.Lock{
					LockedAt: time.Time{},
					ID:       "lock-1",
					Holder:   "bob",
					Reason:   "",
					TokenID:  "",
					JobID:    "",
				}
				f.workspaces.spaces[f.ws] = w
			},
			workspace.ErrClaimLocked,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			f := newClaimFixture()
			counting := &countingClaimStore{
				ClaimStore:   workspace.NewMemoryClaimStore(f.workspaces),
				transactions: atomic.Int32{},
			}

			r, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
				Workspaces:    f.workspaces,
				Versions:      f.versions,
				Deleted:       f.deleted,
				Manual:        c.manual,
				Plans:         claimplantest.Managed,
				CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
				Store:         counting,
				Clock:         nil,
				Now:           time.Now,
				Lease:         0,
			})
			if err != nil {
				t.Fatalf("registry: %v", err)
			}

			req := &workspace.RegisterClaimRequest{
				ViaJobToken: false,
				Audit:       claimAudit(), WorkspaceID: f.ws, Base: f.base, Addresses: []string{"aws_instance.a"},
				Replace: false, Principal: "ada", JobID: "job-1", Trigger: "",
			}
			c.mutate(f, req)

			if _, err = r.Register(t.Context(), req, f.fence); !errors.Is(err, c.want) {
				t.Fatalf("register = %v, want %v", err, c.want)
			}

			if n := counting.transactions.Load(); n != 0 {
				t.Fatalf("the store opened %d transactions, want 0: the registry guard must refuse first", n)
			}
		})
	}
}

var errClaimManualStore = errors.New("the manual lock store does not answer")

// fakeClaimManual is a ManualLocks fake: it covers each unit when lock is set,
// and answers err when err is set.
type fakeClaimManual struct {
	lock bool
	err  error
}

func (f fakeClaimManual) CoveringFor(context.Context, manuallock.Unit, string) (manuallock.Lock, error) {
	var none manuallock.Lock

	switch {
	case f.err != nil:
		return none, f.err
	case f.lock:
		return manuallock.Lock{Since: time.Time{}, Target: noTarget(), Holder: "ops", Reason: "freeze"}, nil
	default:
		return none, manuallock.ErrNotLocked
	}
}

func (f fakeClaimManual) NamespaceLock(context.Context, namespace.Name) (manuallock.Lock, error) {
	var none manuallock.Lock

	return none, manuallock.ErrNotLocked
}

func (f fakeClaimManual) NamespaceLockFor(
	ctx context.Context, unit manuallock.Unit, jobID string,
) (manuallock.Lock, error) {
	return f.CoveringFor(ctx, unit, jobID)
}

func (f fakeClaimManual) PhaseStart(context.Context, manuallock.Unit, string) time.Time {
	var none time.Time

	return none
}

// noTarget returns the zero manual lock target.
func noTarget() manuallock.Target {
	var t manuallock.Target

	return t
}

// claimLayerNow returns the fixed time of the release layer tests.
func claimLayerNow() time.Time { return time.UnixMilli(1_700_000_000_000).UTC() }

// endCountingClaimStore records each call of EndClaimsByJob and ends nothing:
// it holds no check of the cause, so a test sees the guard of the registry
// alone.
type endCountingClaimStore struct {
	workspace.ClaimStore

	ends atomic.Int32
}

func (s *endCountingClaimStore) EndClaimsByJob(
	context.Context, namespace.Fence, string, string, time.Time,
) (int, error) {
	s.ends.Add(1)

	return 1, nil
}

// TestReleaseByJobRefusesAnUnknownCauseBeforeTheStore sends a cause that the
// code did not write to the registry over a store that accepts every cause.
// The registry refuses it with ErrClaimInvalid and never calls the store.
func TestReleaseByJobRefusesAnUnknownCauseBeforeTheStore(t *testing.T) {
	t.Parallel()

	backend := workspacetest.NewMemoryClaimBackend()
	store := &endCountingClaimStore{ClaimStore: backend, ends: atomic.Int32{}}

	registry, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces:    backend,
		Versions:      backend,
		Deleted:       nil,
		Manual:        nil,
		Plans:         claimplantest.Managed,
		CheckApplyJob: func(context.Context, string, workspace.ID) error { return nil },
		Store:         store,
		Clock:         nil,
		Now:           time.Now,
		Lease:         0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}

	for _, cause := range []string{"", "operator said so", "the job ended\nforged"} {
		n, relErr := registry.ReleaseByJob(t.Context(), fence, "job-1", cause, claimLayerNow())
		if !errors.Is(relErr, workspace.ErrClaimInvalid) || n != 0 {
			t.Errorf("release with cause %q = %d, %v, want 0 and ErrClaimInvalid", cause, n, relErr)
		}
	}

	if got := store.ends.Load(); got != 0 {
		t.Fatalf("store ends = %d, want 0", got)
	}

	n, relErr := registry.ReleaseByJob(t.Context(), fence, "job-1", workspace.ClaimEndedByLostRun, claimLayerNow())
	if relErr != nil || n != 1 {
		t.Fatalf("release with a known cause = %d, %v, want the store answer", n, relErr)
	}
}

// TestClaimEndEntryRefusesAnUnknownCause sends each cause straight to the
// builder of the audit entry. Only a cause of the code builds an entry, and
// its reason names that cause.
func TestClaimEndEntryRefusesAnUnknownCause(t *testing.T) {
	t.Parallel()

	end := workspace.ClaimEnd{
		Namespace: "acme", Workspace: "network", ClaimID: "clm-1", JobID: "job-1", Cause: "", At: claimLayerNow(),
	}

	for _, cause := range []string{"", "operator said so", "the job ended\nforged", "THE JOB ENDED"} {
		end.Cause = cause
		if _, err := workspace.ClaimEndEntry(&end); !errors.Is(err, workspace.ErrClaimInvalid) {
			t.Errorf("entry with cause %q: error = %v, want ErrClaimInvalid", cause, err)
		}
	}

	for _, cause := range []string{workspace.ClaimEndedByJob, workspace.ClaimEndedByExpiry, workspace.ClaimEndedByLostRun} {
		end.Cause = cause

		e, err := workspace.ClaimEndEntry(&end)
		if err != nil || e.Reason != "claim ended: "+cause {
			t.Errorf("entry with cause %q = %q, %v, want the reason of the cause", cause, e.Reason, err)
		}
	}
}

// errApplyJobsDown is the error of a reader of jobs that does not answer.
var errApplyJobsDown = errors.New("the job store does not answer")

// answerApplyJob returns a check that answers err for each job.
func answerApplyJob(err error) func(context.Context, string, workspace.ID) error {
	return func(context.Context, string, workspace.ID) error { return err }
}

// applyJobCase is a register call and the check of its job. want is the error.
type applyJobCase struct {
	name  string
	check func(context.Context, string, workspace.ID) error
	job   string
	token bool
	want  error
}

// TestRegistryRefusesAClaimOfAJobThatDoesNotApply sends the claim of a job straight
// to the registry, as if the handler had checked nothing. The registry refuses it
// before the store transaction, for a plan of managed resources and for a strict
// claim. The claim of the local wrapper has no job and passes.
func TestRegistryRefusesAClaimOfAJobThatDoesNotApply(t *testing.T) {
	t.Parallel()

	for _, tc := range []applyJobCase{
		{"no apply phase", answerApplyJob(workspace.ErrClaimNoApply), "job-1", true, workspace.ErrClaimNoApply},
		{"no apply phase and no mark of a job token", answerApplyJob(workspace.ErrClaimNoApply), "job-1", false, workspace.ErrClaimNoApply},
		{"a store that does not answer", answerApplyJob(errApplyJobsDown), "job-1", true, errApplyJobsDown},
		{"a job token with no reader of jobs", nil, "job-1", true, identity.ErrDenied},
		{"a job with no reader of jobs and no mark of a job token", nil, "job-1", false, identity.ErrDenied},
		{"the local wrapper with no reader of jobs", nil, "", false, nil},
		{"a job that applies", answerApplyJob(nil), "job-1", true, nil},
		{"the local wrapper", answerApplyJob(workspace.ErrClaimNoApply), "", false, nil},
	} {
		for kind, plans := range map[string]claimplantest.Plans{
			"managed plan": claimplantest.Managed, "data source": planAnswer("pln-1", true, nil), "unproven plan": nil,
		} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				t.Parallel()

				checkApplyJobLayer(t, tc, plans)
			})
		}
	}
}

// checkApplyJobLayer registers the claim of tc over a registry that reads plans.
func checkApplyJobLayer(t *testing.T, tc applyJobCase, plans claimplantest.Plans) {
	t.Helper()

	f := newClaimFixture()
	memory := workspace.NewMemoryClaimStore(f.workspaces)
	memory.SetCurrentVersions(func(context.Context, workspace.ID) workspace.StateVersionID { return f.base })

	counting := &countingClaimStore{ClaimStore: memory, transactions: atomic.Int32{}}

	r, err := workspace.NewClaimRegistry(workspace.ClaimRegistryConfig{
		Workspaces:    f.workspaces,
		Versions:      f.versions,
		Deleted:       f.deleted,
		Manual:        nil,
		Plans:         plans,
		CheckApplyJob: tc.check,
		Store:         counting,
		Clock:         nil,
		Now:           time.Now,
		Lease:         0,
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	_, err = r.Register(t.Context(), &workspace.RegisterClaimRequest{
		ViaJobToken: tc.token, Audit: claimAudit(), WorkspaceID: f.ws, Base: f.base,
		Addresses: []string{"aws_instance.a"}, Replace: false, Principal: "ada", JobID: tc.job, Trigger: "",
	}, f.fence)
	if !errors.Is(err, tc.want) {
		t.Fatalf("register = %v, want %v", err, tc.want)
	}

	if n := counting.transactions.Load(); (n == 0) != (tc.want != nil) {
		t.Errorf("the store opened %d transactions for the answer %v", n, err)
	}
}
