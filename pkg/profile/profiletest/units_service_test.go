package profiletest_test

import (
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestRollbackKeepsUnits rolls back to a revision whose source was purged and
// made again with the same name. The new revision has the stored ID, and not
// the ID of the new source.
func TestRollbackKeepsUnits(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.create(t)
	f.m.newUnit(t, "other", "opentofu", "network")

	old := profile.UnitRead{Block: "net", Key: "core", Unit: f.m.newUnit(t, "acme", "opentofu", "network")}
	text := []byte(unitReadOf(goodUnit, "[vpc_id]"))

	entry := auditTemplate()
	entry.At, entry.Namespace, entry.Subject = epochTime(), f.ns, "admin"
	entry.Action, entry.Object = "profile:write", string(p.ID)

	_, err := f.m.Save(t.Context(), profile.Anchor{Namespace: f.ns, ID: p.ID, Latest: 1}, profile.Revision{
		Profile: p.ID, Number: 2, Document: text, SHA256: "", Author: "admin", CreatedAt: epochTime(), Reason: "",
		Reads: nil, Units: []profile.UnitRead{old}, Retracted: nil,
	}, f.m.namespaces[f.ns].Fence(), []audit.Entry{entry})
	if err != nil {
		t.Fatalf("store revision 2: %v", err)
	}

	_, r, err := f.svc.Save(t.Context(), actor("admin"), f.target(profile.RefByID(p.ID)),
		profile.Change{Base: 2, Document: []byte("schemaVersion: 1\n"), Reason: ""})
	if err != nil || len(r.Units) != 0 {
		t.Fatalf("Save with no block = %+v, %v, want no sources", r.Units, err)
	}

	f.m.purgeUnit(t, old.Unit)
	f.m.newUnit(t, "acme", "opentofu", "network")

	_, r, err = f.svc.Rollback(t.Context(), actor("admin"), f.target(profile.RefByID(p.ID)), 3, 2)
	if err != nil || !slices.Equal(r.Units, []profile.UnitRead{old}) {
		t.Fatalf("Rollback = %+v, %v, want the source %+v", r.Units, err, old)
	}

	stored, err := f.m.Revision(t.Context(), f.ns, p.ID, profile.At{Number: 4, Tag: ""})
	if err != nil || !slices.Equal(stored.Units, []profile.UnitRead{old}) {
		t.Errorf("stored sources = %+v, %v, want %+v", stored.Units, err, old)
	}
}

// TestSaveUnitOutputsAgain saves the text of a revision with a block again, and then
// goes back to it. The server wrote the ID of the block into the text, and the block
// keeps it.
func TestSaveUnitOutputsAgain(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.m.newUnit(t, "acme", "opentofu", "network")
	target := f.target(profile.RefByID(f.create(t).ID))

	save := func(base int, text []byte) []byte {
		t.Helper()

		_, r, err := f.svc.Save(t.Context(), actor("admin"), target,
			profile.Change{Base: base, Document: text, Reason: ""})
		if err != nil {
			t.Fatalf("save on revision %d: %v", base, err)
		}

		return r.Document
	}

	first := save(1, []byte(unitReadOf(goodUnit, "[vpc_id]")))
	if !strings.Contains(string(first), "id: ent-") {
		t.Fatalf("the stored text has no ID:\n%s", first)
	}

	if again := save(2, first); string(again) != string(first) {
		t.Fatalf("the second save stored\n%s\nwant\n%s", again, first)
	}

	save(3, []byte("schemaVersion: 1\n"))

	_, r, err := f.svc.Rollback(t.Context(), actor("admin"), target, 4, 2)
	if err != nil || string(r.Document) != string(first) {
		t.Fatalf("rollback = %v and\n%s\nwant\n%s", err, r.Document, first)
	}
}
