package job_test

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// orphanStore is a queuedStore whose queued job is an orphan on the first read.
type orphanStore struct {
	*queuedStore

	reads int
}

// Orphans implements job.Store.
func (s *orphanStore) Orphans(context.Context, int) ([]job.Orphan, []job.DamagedRow, error) {
	s.reads++
	if s.reads > 1 {
		return nil, nil, nil
	}

	return []job.Orphan{{Job: s.queued, Missing: false}}, nil, nil
}

// TestReconcileCutsTheReasonOfAnOrphan ends an orphan whose text is longer than the audit log
// takes, in a scheduled run. Without the cut, the audit log refuses the entry, and the job
// stays an orphan in each run.
//
// Guard under test: the cut of the reason in entry.
func TestReconcileCutsTheReasonOfAnOrphan(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	s := &orphanStore{queuedStore: new(queuedStore), reads: 0}
	s.queued = *newFreezeJob(unit.WithUnitID("unt-abc"))
	s.queued.ID = job.ID(job.IDPrefix + strings.Repeat("é", audit.MaxReasonLen))
	s.queued.State = job.StateDispatched

	r, err := job.NewReconciler(reconcilerConfig(func(c *job.ReconcilerConfig) {
		c.Store = s
		c.Namespaces = acmeNamespaces{}
		c.Recheck = noDefaults
		c.Now = freezeTestNow
	}))
	if err != nil {
		t.Fatal(err)
	}

	res, err := r.Reconcile(t.Context())
	if err != nil || res.Ended != 1 || len(s.entries) == 0 {
		t.Fatalf("Reconcile = %+v, %v with %d entries; want one ended orphan", res, err, len(s.entries))
	}

	got := s.entries[0].Reason
	length := utf8.RuneCountInString(got)

	if length != audit.MaxReasonLen || !strings.HasPrefix(got, job.ReconcileName+": job ") {
		t.Errorf("the reason has %d characters, want %d with the prefix: %s", length, audit.MaxReasonLen, got)
	}
}
