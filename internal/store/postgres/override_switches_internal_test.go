package postgres

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestOverridesOfASkippedRowWriteNoEntry skips the update of the namespace row
// with a trigger, so the read finds the row and the write changes none. The
// write must return ErrNotFound and append no entry.
func TestOverridesOfASkippedRowWriteNoEntry(t *testing.T) {
	t.Parallel()

	s := openGateRecordStore(t)
	ns := createAcme(t, s)

	if _, err := s.pool.Exec(t.Context(), `CREATE FUNCTION skip_switches() RETURNS trigger
LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
CREATE TRIGGER skip_switches BEFORE UPDATE OF allow_forced_writes ON namespaces
FOR EACH ROW EXECUTE FUNCTION skip_switches();`); err != nil {
		t.Fatalf("add the trigger: %v", err)
	}

	on := namespace.Overrides{Forced: true, Unlocked: false}
	e := fenceTestEntry(ns.Name, ns.Name.String())

	err := s.SetOverridesRecording(t.Context(), ns.Name, on, ns.Fence(), e)
	if !errors.Is(err, namespace.ErrNotFound) {
		t.Errorf("write of a skipped row = %v, want ErrNotFound", err)
	}

	page, err := s.List(t.Context(), ns.Name, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries: %v", err)
	}

	for i := range page.Entries {
		if page.Entries[i].Action == e.Action {
			t.Errorf("entry of a write that changed no row: %+v", page.Entries[i])
		}
	}
}
