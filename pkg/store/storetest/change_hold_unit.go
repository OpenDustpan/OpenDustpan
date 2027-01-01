package storetest

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
)

// testUnitOpenings reads a page with several openings of one unit, a unit
// with none, and an opening on another page. Ended and live rows stay out.
func testUnitOpenings(t *testing.T, w ChangeHoldWorld) {
	t.Helper()

	s, ok := w.Updates.(changehold.UnitReader)
	if !ok {
		t.Fatal("the inventory store has no unit hold reader")
	}

	f := newFixture(t, w.Updates)
	id := mustStackID(t, f.s, f.ref).String()
	other := mustStackID(t, f.s, f.other(t)).String()
	w.Exec(t, OpenHoldStatement(id))
	w.Exec(t, openHoldOfJob(id, "job-second"))
	w.Exec(t, openHoldOfJob(id, "job-released"))
	w.Exec(t, openHoldOfJob(id, "job-live"))
	w.Exec(t, OpenHoldStatement(other))
	w.Exec(t, "UPDATE change_holds SET namespace_id = (SELECT id FROM namespaces WHERE name = 'acme'), tool = 'pulumi'")
	w.Exec(t, "UPDATE change_holds SET opened_at_ms = 2, open_code = 'restored' WHERE job_id = 'job-second'")
	w.Exec(t, "UPDATE change_holds SET ended_at_ms = 2, end_kind = 'released', ended_by = 'user:omar', "+
		"end_reason = 'checked' WHERE job_id = 'job-released'")
	w.Exec(t, "UPDATE change_holds SET opened_at_ms = NULL, open_code = '' WHERE job_id = 'job-live'")

	ctx := t.Context()
	got, err := s.OpenUnitHolds(ctx, "acme", []string{id, "stk-missing"})
	if err != nil || len(got) != 2 {
		t.Fatalf("unit holds = %v, %v, want two openings", got, err)
	}
	if got[0].UnitID != id || got[0].Reference != "pulumi:acme/web/prod" ||
		!got[0].OpenedAt.Equal(time.UnixMilli(1)) || got[0].Reason != changehold.OpenLeaseEnded ||
		got[1].UnitID != id || got[1].Reason != changehold.OpenRestored {
		t.Fatalf("wrong units or order: %v", got)
	}

	got, err = s.OpenUnitHolds(ctx, "other", []string{id})
	if err != nil || len(got) != 0 {
		t.Fatalf("another namespace got %v, %v", got, err)
	}
}
