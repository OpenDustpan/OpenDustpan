package sqlite

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/objectcontext"
)

// A restored row names a collection ID from another namespace. Only the
// collection lookup in the correct namespace can reach the malformed fields.
func TestObjectContextBatchRestoredRow(t *testing.T) {
	t.Parallel()
	s, ns, _ := membershipSetup(t)
	other := ns
	other.ID = namespace.NewID()
	other.Name = "other"
	if err := s.CreateNamespace(t.Context(), other); err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	const insert = `INSERT INTO object_context
 (namespace_id, object_kind, object_id, tool, resource_key, source, fields, warning,
 item_id, item_seq, marks_seq, updated_at_ms, updated_by)
 SELECT n.id, 'collection', c.id, '', '', 'api', '{', '', '', 0, 0, 0, 'canary'
 FROM namespaces n CROSS JOIN collections c
 WHERE n.name='other' AND c.namespace='acme' AND c.name_key='payments'`
	if _, err := s.conn.ExecContext(t.Context(), insert); err != nil {
		t.Fatal(err)
	}
	refs := []objectcontext.Ref{
		objectcontext.CollectionRef(ns.Name, "payments"),
		objectcontext.CollectionRef(other.Name, "payments"),
	}
	if got, err := s.Entries(t.Context(), refs); err != nil || got != nil {
		t.Fatalf("foreign collection row: got %v, %v", got, err)
	}

	const move = `UPDATE object_context SET namespace_id=(SELECT id FROM namespaces WHERE name='acme') WHERE updated_by='canary'`
	if _, err := s.conn.ExecContext(t.Context(), move); err != nil {
		t.Fatal(err)
	}
	got, err := s.Entries(t.Context(), refs)
	if got != nil || err == nil || !strings.Contains(err.Error(), "decode context fields") {
		t.Fatalf("malformed fields: got %v, %v, want no entries and a decode error", got, err)
	}
}
