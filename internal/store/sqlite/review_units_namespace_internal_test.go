package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
)

// reviewForeignNamespaces are namespace names that are not acme: another
// namespace, a prefix, a longer name, another case, and the empty name.
func reviewForeignNamespaces() []string {
	return []string{"other", "acm", "acme-x", "ACME", ""}
}

// stackRowOf returns a stack row with the ID id in the namespace ns.
func stackRowOf(id, ns string) db.ReviewStacksByIDsRow {
	var row db.ReviewStacksByIDsRow

	row.ID = id
	row.Namespace = ns

	return row
}

// Layer: the adapter filter, alone. Rows of five namespaces go in, and only the
// rows of acme come out.
func TestKeepNamespaceKeepsOnlyTheExactNamespace(t *testing.T) {
	t.Parallel()

	rows := []db.ReviewStacksByIDsRow{
		stackRowOf("a", "acme"), stackRowOf("b", "ACME"), stackRowOf("c", "acm"),
		stackRowOf("d", "acme-x"), stackRowOf("e", ""), stackRowOf("f", "acme"),
	}

	kept := keepNamespace("acme", rows, func(r *db.ReviewStacksByIDsRow) string { return r.Namespace })
	if len(kept) != 2 || kept[0].ID != "a" || kept[1].ID != "f" {
		t.Fatalf("keepNamespace(acme) = %+v, want the rows a and f", kept)
	}

	none := keepNamespace("", rows[:4], func(r *db.ReviewStacksByIDsRow) string { return r.Namespace })
	if len(none) != 0 {
		t.Fatalf("keepNamespace(empty name) = %+v, want none", none)
	}
}

// Layer: the SQL predicate, alone. The queries run with the ID of a unit of
// acme and the name of another namespace, as if the adapter filter did not
// exist, and return no row. The control case with acme returns the unit, so the
// test cannot pass because the rows are missing.
func TestReviewUnitsQueriesFilterByNamespace(t *testing.T) {
	t.Parallel()

	s, _, wsID := membershipSetup(t)
	ctx := t.Context()

	const stackSQL = `INSERT INTO stacks (namespace, project, name, id, version, created_at_ms, updated_at_ms)
VALUES ('acme', 'web', 'prod', 'stk-1', 0, 1, 1)`

	if _, err := s.conn.ExecContext(ctx, stackSQL); err != nil {
		t.Fatalf("insert the stack: %v", err)
	}

	q := db.New(s.conn)

	stacks, err := q.ReviewStacksByIDs(ctx, db.ReviewStacksByIDsParams{Namespace: "acme", Ids: []string{"stk-1"}})
	if err != nil || len(stacks) != 1 {
		t.Fatalf("stack in acme = %v, %v, want one row", stacks, err)
	}

	workspaces, err := q.ReviewWorkspacesByIDs(ctx, db.ReviewWorkspacesByIDsParams{
		Namespace: "acme", Ids: []string{string(wsID)},
	})
	if err != nil || len(workspaces) != 1 {
		t.Fatalf("workspace in acme = %v, %v, want one row", workspaces, err)
	}

	for _, ns := range reviewForeignNamespaces() {
		stacks, err = q.ReviewStacksByIDs(ctx, db.ReviewStacksByIDsParams{Namespace: ns, Ids: []string{"stk-1"}})
		if err != nil || len(stacks) != 0 {
			t.Errorf("stack of acme in namespace %q = %v, %v, want no row", ns, stacks, err)
		}

		workspaces, err = q.ReviewWorkspacesByIDs(ctx, db.ReviewWorkspacesByIDsParams{
			Namespace: ns, Ids: []string{string(wsID)},
		})
		if err != nil || len(workspaces) != 0 {
			t.Errorf("workspace of acme in namespace %q = %v, %v, want no row", ns, workspaces, err)
		}
	}
}
