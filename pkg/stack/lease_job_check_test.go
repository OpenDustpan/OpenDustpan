package stack_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/stack"
)

// startByJob creates an update on the service of f and starts it as the job
// token of job-1 does.
func (f updatesFixture) startByJob(t *testing.T) stack.Started {
	t.Helper()

	u, err := f.svc.Create(stack.WithJob(t.Context(), "job-1"), f.ref, stack.Plan{
		Kind: stack.KindUpdate, DryRun: false, CreatedBy: "", RestoredFrom: 0, GitHead: "",
		GateBasis: "",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	s, err := f.svc.StartBy(
		t.Context(), f.ref, u.ID, stack.StartedBy{TokenID: "", JobID: "job-1", CLIVersion: "", GateRevision: ""}, 0,
	)
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	return s
}

// blobCount returns the number of blobs in the store of f.
func (f updatesFixture) blobCount(t *testing.T) int {
	t.Helper()

	m, ok := f.blobs.(*memBlob)
	if !ok {
		t.Fatalf("fixture blobs = %T, want *memBlob", f.blobs)
	}

	listed, err := m.list(t.Context(), "")
	if err != nil {
		t.Fatalf("list blobs: %v", err)
	}

	return len(listed)
}

// endJob ends the job of every update of f.
func (f updatesFixture) endJob() {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()

	f.store.jobEnded = true
}

// TestLeaseRequestsRefuseWhenTheJobEnded sends each lease request of an update
// that a job started, after the job ended. The store of the fixture accepts
// each write, so the check of the service refuses the request alone. It writes
// no blob and changes no update.
func TestLeaseRequestsRefuseWhenTheJobEnded(t *testing.T) {
	t.Parallel()

	for _, r := range leaseRequests() {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()

			checkJobEndRefusal(t, r)
		})
	}
}

// checkJobEndRefusal runs r while the job runs, ends the job, and proves that r
// answers ErrJobClaimEnded and changes nothing.
func checkJobEndRefusal(t *testing.T, r leaseRequest) {
	t.Helper()

	f := newJobUpdates(t)
	s := f.startByJob(t)

	if err := r.do(f.svc, f, s); errors.Is(err, stack.ErrLeaseInvalid) {
		t.Fatalf("%s while the job runs: %v", r.name, err)
	}

	before, err := f.svc.Get(t.Context(), f.ref, s.Update.ID)
	if err != nil {
		t.Fatalf("get before: %v", err)
	}

	blobs := f.blobCount(t)

	f.endJob()

	err = r.do(f.svc, f, s)
	if !errors.Is(err, stack.ErrJobClaimEnded) || !errors.Is(err, stack.ErrLeaseInvalid) {
		t.Fatalf("%s after the job = %v, want ErrJobClaimEnded, which wraps ErrLeaseInvalid", r.name, err)
	}

	after, err := f.svc.Get(t.Context(), f.ref, s.Update.ID)
	if err != nil || after != before {
		t.Fatalf("a refused %s changed the update: %+v -> %+v, %v", r.name, before, after, err)
	}

	if got := f.blobCount(t); got != blobs {
		t.Fatalf("a refused %s left %d blobs, want %d", r.name, got, blobs)
	}
}

// TestWrongLeaseLearnsNothingOfTheJob sends a lease that is not the one of the
// update after the job ended: the answer does not tell that the job ended.
func TestWrongLeaseLearnsNothingOfTheJob(t *testing.T) {
	t.Parallel()

	f := newJobUpdates(t)
	s := f.startByJob(t)
	f.endJob()

	wrong, err := token.New()
	if err != nil {
		t.Fatalf("new lease token: %v", err)
	}

	for _, r := range leaseRequests() {
		hostile := s
		hostile.Token = wrong

		err := r.do(f.svc, f, hostile)
		if !errors.Is(err, stack.ErrLeaseInvalid) || errors.Is(err, stack.ErrJobClaimEnded) {
			t.Errorf("%s with a wrong lease = %v, want ErrLeaseInvalid and not ErrJobClaimEnded", r.name, err)
		}
	}
}

// TestLeaseHolderSavesUnderTheLease shows which save of the store each caller
// uses: a renewal and an end use the save that checks the job, and a cancel by
// a person uses the save that does not, also after the job ended.
func TestLeaseHolderSavesUnderTheLease(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		do     func(f updatesFixture, s stack.Started) error
		name   string
		leased int
	}{
		{name: "renew", leased: 1, do: func(f updatesFixture, s stack.Started) error {
			_, err := f.svc.Renew(t.Context(), f.ref, s.Update.ID, s.Token, stack.DefaultLease)

			return err
		}},
		{name: "complete", leased: 1, do: func(f updatesFixture, s stack.Started) error {
			_, err := f.svc.Complete(t.Context(), f.ref, s.Update.ID, s.Token, stack.StatusSucceeded)

			return err
		}},
		{name: "cancel", leased: 0, do: func(f updatesFixture, s stack.Started) error {
			f.endJob()

			_, err := f.svc.Cancel(t.Context(), f.ref, s.Update.ID)

			return err
		}},
	} {
		f := newJobUpdates(t)
		s := f.startByJob(t)

		if err := tc.do(f, s); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}

		if f.store.leasedSaves != tc.leased || f.store.saves != 1 {
			t.Errorf("%s made %d saves, %d of them under the lease; want 1 and %d",
				tc.name, f.store.saves, f.store.leasedSaves, tc.leased)
		}
	}
}

// TestImportByAJobNamesTheJob imports state as a job. The start of the import has
// only the job of the context, and the update keeps it, so that the store can check
// its claim.
func TestImportByAJobNamesTheJob(t *testing.T) {
	t.Parallel()

	f := newJobUpdates(t)

	u, err := f.svc.Import(
		stack.WithJob(t.Context(), "job-1"), f.ref, "alice", checkpoint(0, `{"imported":true}`),
	)
	if err != nil {
		t.Fatalf("import: %v", err)
	}

	stored, err := f.svc.Get(t.Context(), f.ref, u.ID)
	if err != nil {
		t.Fatalf("get the import: %v", err)
	}

	if stored.JobID != "job-1" {
		t.Errorf("job of the import = %q, want job-1", stored.JobID)
	}
}
