package jobstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestCloneJobCopiesTheProxyLogs proves that the end of the proxy logs of a
// cloned job does not change the job that a transaction read.
func TestCloneJobCopiesTheProxyLogs(t *testing.T) {
	t.Parallel()

	var (
		cur job.Job
		l   job.ProxyLog
		v   job.LogRef
	)

	v.ID, l.Session, l.Log = "jlv-1", "rps-1", &v
	cur.Phases = make([]job.Phase, 1)
	cur.Phases[0].ProxyLogs = []job.ProxyLog{l}

	next := cloneJob(&cur)
	if job.EndProxyLogs(&next, 0, nil, time.Unix(1700000000, 0)) == nil {
		t.Fatal("EndProxyLogs ended no log")
	}

	if got := cur.Phases[0].ProxyLogs[0]; !got.EndedAt.IsZero() || !got.Log.ClosedAt.IsZero() {
		t.Fatalf("the end of the clone changed the job that was read: %+v, %+v", got, *got.Log)
	}
}

// auditTx is a transaction that counts the audit entries of a test.
type auditTx struct {
	Tx

	entries int
}

func (a *auditTx) AppendAudit(_ context.Context, e []audit.Entry) error {
	a.entries += len(e)

	return nil
}

// TestEndProxyLogsRefusesAnEntryThatIsNotValid sends a hostile stored value
// directly to the end of the phase, as if the decode had passed it.
func TestEndProxyLogsRefusesAnEntryThatIsNotValid(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	for operation, want := range map[string]error{"op-1": nil, "op\rFAKE": ErrDamaged} {
		var (
			cur job.Job
			l   job.ProxyLog
		)

		l.Session, l.RulesDigest = "rps-1", strings.Repeat("ab", 32)
		cur.ID, cur.Spec.Unit = "job-1", unit.WithUnitID("unt-1")
		cur.State, cur.Phases = job.StateRunning, make([]job.Phase, 1)
		cur.Phases[0].Kind, cur.Phases[0].Operation, cur.Phases[0].ProxyLogs = job.PhasePlan, operation, []job.ProxyLog{
			l,
		}

		next := cloneJob(&cur)
		next.State = job.StateCanceled

		tx := &auditTx{Tx: nil, entries: 0}

		err := endProxyLogs(t.Context(), tx, &phaseEnd{cur: &cur, next: &next, op: nil, now: time.Unix(1700000000, 0)})
		if !errors.Is(err, want) || errors.Is(err, job.ErrInvalid) || (want == nil) != (tx.entries == 1) {
			t.Errorf("operation %q: endProxyLogs = %v with %d entries, want %v", operation, err, tx.entries, want)
		}
	}
}
