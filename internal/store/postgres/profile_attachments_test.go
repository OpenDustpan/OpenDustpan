package postgres_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/outputshare/outputsharetest"
	"opendustpan.org/opendustpan/pkg/profile/profiletest"
)

// withAttachments sets in out the attachment store of s, the hooks that make
// and change units and collections through s, and the raw write of a row.
func withAttachments(s *postgres.Store, out profiletest.Store) profiletest.Store {
	var none outputsharetest.Harness

	// The suite made the namespace already, so the hooks read its fence.
	none.Namespace = func(t *testing.T, name string) namespace.Fence {
		t.Helper()

		ns, err := s.GetNamespace(t.Context(), namespace.Name(name))
		if err != nil {
			t.Fatalf("get namespace %s: %v", name, err)
		}

		return ns.Fence()
	}
	h := outputsharetest.WithUnits(none, s)
	at := func(unit, coll identity.Object) outputshare.Placement {
		return outputshare.Placement{Unit: unit, Collection: coll}
	}

	out.Attachments = s.ProfileAttachments()
	out.NewUnit = func(t *testing.T, ns, tool, name string) identity.Object {
		t.Helper()

		return h.Unit(t, tool, namespace.Name(ns), name, "").Unit
	}
	out.PlaceUnit = func(
		t *testing.T, ns namespace.Name, name, collection string,
	) (identity.Object, identity.Object) {
		t.Helper()

		p := h.Unit(t, outputsharetest.ToolOpenTofu, ns, name, collection)

		return p.Unit, p.Collection
	}
	out.MoveUnit = func(t *testing.T, unit, from identity.Object, to string) identity.Object {
		t.Helper()

		return h.MoveUnit(t, at(unit, from), to).Collection
	}
	out.DeleteUnit = func(t *testing.T, unit identity.Object) {
		t.Helper()
		h.RemoveUnit(t, at(unit, identity.Object{}))
	}
	out.PurgeUnit = func(t *testing.T, unit identity.Object) {
		t.Helper()
		h.PurgeUnit(t, at(unit, identity.Object{}))
	}
	out.RemakeCollection = h.RemakeCollection
	out.InsertAttachmentRow = func(t *testing.T, ns namespace.Name, r map[string]any) error {
		t.Helper()

		return s.ExecForTest(t.Context(),
			`INSERT INTO profile_attachments (namespace_id, id, profile_id, object_kind, object_id, tag, "position",
				authority_id, created_by, created_at_ms, version)
			SELECT id, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11 FROM namespaces WHERE name = $1`,
			ns.String(), r["id"], r["profile_id"], r["object_kind"], r["object_id"], r["tag"],
			r["position"], r["authority_id"], r["created_by"], r["created_at_ms"], r["version"],
		)
	}

	out.RunStatement = func(t *testing.T, statement string) error {
		t.Helper()

		return s.ExecForTest(t.Context(), statement)
	}
	out.DropAttachmentChecks = func(t *testing.T) {
		t.Helper()

		err := s.ExecForTest(
			t.Context(),
			`ALTER TABLE profile_attachments DROP CONSTRAINT profile_attachments_id_check`,
		)
		if err != nil {
			t.Fatalf("drop the checks: %v", err)
		}
	}

	return out
}
