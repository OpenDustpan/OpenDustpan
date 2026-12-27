package jobstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// lateTx is a transaction with one job row, a clock and no live claim.
type lateTx struct {
	Tx

	row Row
	now time.Time
}

func (l *lateTx) Job(context.Context, job.ID) (Row, bool, error) { return l.row, true, nil }

func (l *lateTx) Now(context.Context) (time.Time, error) { return l.now, nil }

func (*lateTx) CheckClaim(context.Context, durable.Claim) error { return durable.ErrClaimLost }

// lateRow returns the row of a job whose claim 3 of runner-1 ended the plan phase at
// end, with the claim.
func lateRow(t *testing.T, end time.Time) (Row, job.PhaseClaim) {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	var (
		j job.Job
		l job.ProxyLog
		c job.PhaseClaim
		r Row
	)

	l.Session, l.Owner, l.Token, l.OpenedAt, l.EndedAt = "rps-1", "runner-1", 3, end.Add(-time.Minute), end
	l.EndedPhase = true
	l.RulesDigest = "abababababababababababababababababababababababababababababababab"
	j.ID, j.State, j.Spec.Unit, j.Phases = "job-1", job.StateSucceeded, unit.WithUnitID("unt-1"), make([]job.Phase, 1)
	j.Spec.Operation, j.Spec.Executor, j.Source = job.OperationPlan, job.ExecutorRunner, job.SourceAPI
	j.Phases[0].Kind, j.Phases[0].Operation, j.Phases[0].ProxyLogs = job.PhasePlan, "dop-1", []job.ProxyLog{l}

	body, err := encodeBody(&j)
	if err != nil {
		t.Fatalf("encode the job: %v", err)
	}

	r.ID, r.Namespace, r.UnitID, r.State, r.Body = j.ID, "acme", "unt-1", j.State, body
	c.Job, c.Fence.Namespace = j.ID, "acme"
	c.Claim.Operation, c.Claim.Owner, c.Claim.Token = "dop-1", "runner-1", 3

	return r, c
}

// TestClaimedLogUsesTheClockOfTheDatabase is the hostile table of the store layer for
// a write after the end of a phase, with no help from the recorder or the handler.
//
// Guards under test: the step, the namespace and the time in claimedLog.
func TestClaimedLogUsesTheClockOfTheDatabase(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	for name, tt := range map[string]struct {
		now  time.Time
		step string
		ns   namespace.Name
		want error
	}{
		"in time":               {end.Add(30 * time.Second), job.ProxyLogStep, "acme", nil},
		"one millisecond after": {end.Add(30*time.Second + time.Millisecond), job.ProxyLogStep, "acme", job.ErrClaimLost},
		"a clock before":        {end.Add(-time.Second), job.ProxyLogStep, "acme", job.ErrClaimLost},
		"a step log":            {end, "plan", "acme", job.ErrClaimLost},
		"another namespace":     {end, job.ProxyLogStep, "other", job.ErrNotFound},
	} {
		row, c := lateRow(t, end)
		c.Fence.Namespace = tt.ns

		_, key, err := claimedLog(t.Context(), &lateTx{Tx: nil, row: row, now: tt.now}, &c, tt.step)
		if !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
			t.Errorf("%s: claimedLog = %v, want %v", name, err, tt.want)
		}

		if err == nil && !key.LateAt.Equal(tt.now) {
			t.Errorf("%s: the key has the time %s, want the time of the database %s", name, key.LateAt, tt.now)
		}
	}
}

func (*lateTx) Chunk(context.Context, namespace.Name, string, int) (job.ChunkRow, bool, error) {
	return job.ChunkRow{SHA256: "", Size: 0, Confirmed: false, BlobKey: ""}, false, nil
}

// TestConfirmChunkChecksTheTimes sends the confirm of a late batch directly: the phase can
// end between the reserve and the confirm.
//
// Guard under test: CheckLateRecords in confirmChunk.
func TestConfirmChunkChecksTheTimes(t *testing.T) {
	t.Parallel()

	end := time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)

	for _, tt := range []struct {
		newest time.Time
		late   bool
	}{{end, false}, {end.Add(time.Millisecond), true}} {
		row, c := lateRow(t, end)

		var confirm job.ChunkConfirm

		confirm.Step, confirm.Version, confirm.Newest = job.ProxyLogStep, "jlv-1", tt.newest

		// The transaction has no chunk, so a confirm in time ends with ErrInvalid.
		_, err := confirmChunk(t.Context(), &lateTx{Tx: nil, row: row, now: end}, &c, &confirm)
		if !errors.Is(err, job.ErrInvalid) || errors.Is(err, job.ErrLateRequest) != tt.late {
			t.Errorf("confirm with a request at %s = %v, want late %t", tt.newest, err, tt.late)
		}
	}
}
