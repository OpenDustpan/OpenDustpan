package jobtoken

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/jobclaim"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

var errRecheckDriver = errors.New("driver text")

type downStore struct{ Store }

func (downStore) GetByDigest(context.Context, Digest) (Match, error) {
	return Match{}, errRecheckDriver
}

// TestRecheckHidesStoreText calls the check of the service without
// jobclaim.Recheck, which hides the text again. So this layer has its own test.
func TestRecheckHidesStoreText(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatal(err)
	}

	var (
		token Token
		p     identity.Principal
		j     job.Job
		phase job.Phase
	)

	token.JobID, token.StarterID, token.Namespace, token.ClaimOperation = "job-1", "prn-alice", "acme", "op-1"
	token.Unit = unit.WithUnitID("unt-1")
	p.Subject = "alice"
	phase.Operation = "op-1"
	j.ID, j.State, j.StartedBy, j.StartedByID = token.JobID, job.StateRunning, p.Subject, token.StarterID
	j.Spec.Unit = token.Unit
	j.Phases = []job.Phase{phase}

	verify := NewService(downStore{Store: nil}, nil).recheck(token, p)

	got := verify(t.Context(), p, &j)
	if !errors.Is(got, jobclaim.ErrUnavailable) || errors.Is(got, errRecheckDriver) {
		t.Fatalf("check with a failed store = %v, want only %v", got, jobclaim.ErrUnavailable)
	}
}
