package jobproxytest

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/rulestore"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// docSameID uses the ID of docA for another host, so it cannot be joined
// with docA.
func docSameID() []byte {
	return []byte(`{"rules":[{"id":"api","operations":["plan"],"host":"other.example.com","mode":"tunnel"}]}`)
}

// docOtherMode gives the host and port of docA another mode, so it cannot
// be joined with docA.
func docOtherMode() []byte {
	return []byte(`{"rules":[{"id":"api-tunnel","operations":["plan"],"host":"api.example.com","mode":"tunnel"}]}`)
}

// docMirror is a namespace set that can be joined with docA and docB.
func docMirror() []byte {
	return []byte(`{"rules":[{"id":"mirror","operations":["plan"],"host":"mirror.example.com","mode":"tunnel"}]}`)
}

// joinCases lists the rules of the port for the join of the scopes of a unit.
func joinCases() []suiteCase {
	return []suiteCase{
		{"put of a unit set that cannot be joined with the namespace set returns scope conflict", putUnitConflict},
		{"put of a namespace set that cannot be joined with a unit set returns scope conflict", putNamespaceConflict},
		{"the sets of another namespace are not joined with a put", putOtherNamespaceNoConflict},
		{"list units returns the set of each unit of the namespace in unit ID order", listUnitsOrder},
		{"list units of an invalid namespace returns invalid", listUnitsInvalid},
	}
}

// wantScopeConflict fails the test unless err is a scope conflict that names
// the proxy rule id.
func wantScopeConflict(t *testing.T, err error, id string) {
	t.Helper()

	switch {
	case !errors.Is(err, rulestore.ErrScopeConflict):
		t.Fatalf("Put: got %v, want ErrScopeConflict", err)
	case !errors.Is(err, jobproxy.ErrInvalid):
		t.Fatalf("Put: got %v, want it to wrap jobproxy.ErrInvalid", err)
	case !strings.Contains(err.Error(), "proxy rule "+id):
		t.Fatalf("Put: %q does not name proxy rule %s", err.Error(), id)
	default:
		// The refusal names the rule.
	}
}

func putUnitConflict(t *testing.T, h Harness) {
	t.Helper()

	put(t, h, nsScope(nsAcme), docA(), 0)

	fence := h.Namespace(t, nsAcme)

	hostile := []struct {
		doc []byte
		id  string
	}{
		{docSameID(), "api"},
		{docOtherMode(), "api-tunnel"},
	}

	for _, tc := range hostile {
		_, err := h.Store.Put(t.Context(), change(unit(nsAcme, unitA), tc.doc, 0), fence, entry(nsAcme))
		wantScopeConflict(t, err, tc.id)
	}

	wantNotFound(t, h, unit(nsAcme, unitA))

	if n := len(h.Audit(t, nsAcme)); n != 1 {
		t.Fatalf("the audit log holds %d entries, want 1: a refused put appends none", n)
	}
}

func putNamespaceConflict(t *testing.T, h Harness) {
	t.Helper()

	put(t, h, unit(nsAcme, unitA), docB(), 0)
	put(t, h, unit(nsAcme, unitB), docA(), 0)

	fence := h.Namespace(t, nsAcme)

	for _, doc := range [][]byte{docSameID(), docOtherMode()} {
		_, err := h.Store.Put(t.Context(), change(nsScope(nsAcme), doc, 0), fence, entry(nsAcme))
		wantScopeConflict(t, err, "api")

		if !strings.Contains(err.Error(), unitB) {
			t.Fatalf("Put: %q does not name unit %s", err.Error(), unitB)
		}
	}

	wantNotFound(t, h, nsScope(nsAcme))
}

func putOtherNamespaceNoConflict(t *testing.T, h Harness) {
	t.Helper()

	put(t, h, nsScope(nsOther), docA(), 0)
	put(t, h, unit(nsOther, unitA), docB(), 0)

	put(t, h, unit(nsAcme, unitA), docSameID(), 0)
	put(t, h, nsScope(nsAcme), docB(), 0)
}

func listUnitsOrder(t *testing.T, h Harness) {
	t.Helper()

	put(t, h, unit(nsAcme, unitB), docB(), 0)
	put(t, h, unit(nsAcme, unitA), docA(), 0)
	put(t, h, nsScope(nsAcme), docMirror(), 0)
	put(t, h, unit(nsOther, unitA), docA(), 0)

	h.Namespace(t, "empty")

	empty, err := h.Store.ListUnits(t.Context(), "empty")
	if err != nil || len(empty) != 0 {
		t.Fatalf("ListUnits of a namespace with no unit set = %v, %v, want none", empty, err)
	}

	got, err := h.Store.ListUnits(t.Context(), nsAcme)
	if err != nil {
		t.Fatalf("ListUnits: %v", err)
	}

	if len(got) != 2 || got[0].Scope != unit(nsAcme, unitA) || got[1].Scope != unit(nsAcme, unitB) {
		t.Fatalf("ListUnits = %+v, want the sets of %s and %s of %s", got, unitA, unitB, nsAcme)
	}

	if got[0].Digest != rulestore.DocumentDigest(docA()) || got[0].Version != 1 {
		t.Fatalf("ListUnits[0] = %+v, want docA at version 1", got[0])
	}
}

func listUnitsInvalid(t *testing.T, h Harness) {
	t.Helper()

	for _, ns := range []string{"", "../acme", "Acme Corp"} {
		if _, err := h.Store.ListUnits(t.Context(), namespace.Name(ns)); !errors.Is(err, jobproxy.ErrInvalid) {
			t.Fatalf("ListUnits(%q): got %v, want ErrInvalid", ns, err)
		}
	}
}
