package jobstore_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func purgeEntry() audit.Entry {
	var e audit.Entry

	e.At = time.UnixMilli(1700000000000).UTC()
	e.Subject = "ana"
	e.Hash = "a1"

	return e
}

// TestNewTombstone checks the prefix of each tool: it ends at the unit, so it
// covers no other unit.
func TestNewTombstone(t *testing.T) {
	t.Parallel()

	const ns namespace.ID = "ns-0123456789abcdef"

	cases := []struct{ tool, id, dir string }{
		{tool: stack.InventoryTool, id: "stk-1", dir: "pulumi"},
		{tool: workspace.InventoryTool, id: "ws-1", dir: "tofu"},
	}
	for _, tc := range cases {
		unit := history.Unit{Namespace: "acme", Tool: tc.tool, ID: tc.id}

		got, err := jobstore.NewTombstone(ns, unit, purgeEntry())
		if err != nil {
			t.Fatalf("NewTombstone of %s = %v", tc.tool, err)
		}

		if len(got.Prefixes) != 1 || !strings.Contains(got.Prefixes[0], string(ns)) ||
			!strings.HasSuffix(got.Prefixes[0], tc.dir+"/"+tc.id+"/") {
			t.Errorf("prefixes of %s = %q, want one that ends in %s/%s/", tc.tool, got.Prefixes, tc.dir, tc.id)
		}

		if got.AuditHash != "a1" || got.By.Subject != "ana" {
			t.Errorf("tombstone = %+v, want the hash and the person of the entry", got)
		}
	}

	unit := history.Unit{Namespace: "acme", Tool: "other", ID: "x-1"}
	if _, err := jobstore.NewTombstone(ns, unit, purgeEntry()); !errors.Is(err, history.ErrInvalidTombstone) {
		t.Errorf("NewTombstone of an unknown tool = %v, want ErrInvalidTombstone", err)
	}
}

// TestFromTombstoneRowRefusesHostileRows checks a row of a backup, which is
// untrusted, as if no other check ran.
func TestFromTombstoneRowRefusesHostileRows(t *testing.T) {
	t.Parallel()

	valid := jobstore.TombstoneRow{
		ID: "tmb-1", Namespace: "acme", Tool: stack.InventoryTool, UnitID: "stk-1", ActorSubject: "ana",
		ActorTokenID: "", ActorJobID: "", AuditHash: "a1", ItemKeyIDs: "[]", Prefixes: `["a/b/"]`, PurgedAtMs: 1,
	}
	if _, err := jobstore.FromTombstoneRow(valid, nil); err != nil {
		t.Fatalf("valid row = %v", err)
	}

	cases := []struct {
		change func(r *jobstore.TombstoneRow)
		name   string
	}{
		{name: "ID", change: func(r *jobstore.TombstoneRow) { r.ID = "x" }},
		{name: "person", change: func(r *jobstore.TombstoneRow) { r.ActorSubject = "" }},
		{name: "prefix that is not JSON", change: func(r *jobstore.TombstoneRow) { r.Prefixes = "a/" }},
		{name: "no prefix", change: func(r *jobstore.TombstoneRow) { r.Prefixes = "[]" }},
		{name: "empty prefix", change: func(r *jobstore.TombstoneRow) { r.Prefixes = `[""]` }},
		{name: "parent directory", change: func(r *jobstore.TombstoneRow) { r.Prefixes = `["a/../"]` }},
		{name: "item keys", change: func(r *jobstore.TombstoneRow) { r.ItemKeyIDs = `["x"]` }},
		{name: "unit", change: func(r *jobstore.TombstoneRow) { r.UnitID = "" }},
	}
	for _, tc := range cases {
		row := valid
		tc.change(&row)

		if _, err := jobstore.FromTombstoneRow(row, nil); err == nil {
			t.Errorf("%s: the row was accepted", tc.name)
		}
	}
}

func TestCheckNewTombstone(t *testing.T) {
	t.Parallel()

	unit := history.Unit{Namespace: "acme", Tool: stack.InventoryTool, ID: "stk-1"}
	good, err := jobstore.NewTombstone("ns-0123456789abcdef", unit, purgeEntry())
	if err != nil {
		t.Fatalf("make a tombstone: %v", err)
	}

	bad := good
	bad.ID = ""
	for _, tc := range []struct {
		want    error
		record  history.Tombstone
		targets []string
		ns      namespace.Name
		name    string
	}{
		{name: "valid", record: good, ns: unit.Namespace, targets: []string{"one", "two"}, want: nil},
		{name: "no ID", record: bad, ns: unit.Namespace, targets: nil, want: history.ErrInvalidTombstone},
		{name: "foreign fence", record: good, ns: "other", targets: nil, want: namespace.ErrFenced},
		{name: "reserved target", record: good, ns: unit.Namespace, targets: []string{history.LiveTarget}, want: history.ErrInvalidTombstone},
		{name: "duplicate", record: good, ns: unit.Namespace, targets: []string{"one", "one"}, want: history.ErrInvalidTombstone},
	} {
		fence := namespace.Fence{Namespace: tc.ns, FailoverVersion: 1}
		if got := jobstore.CheckNewTombstone(tc.record, tc.targets, fence); !errors.Is(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
