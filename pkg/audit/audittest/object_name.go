package audittest

import (
	"maps"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// objectNameCase is one entry of testObjectName: the name that an entry of
// object with kind and outcome holds.
type objectNameCase struct {
	want    map[string]string
	object  string
	kind    audit.Kind
	outcome audit.Outcome
}

// testObjectName proves that the store puts the name and the namespace of each
// service principal that the object of a change names into the entry, also
// after the principal is deleted, and that a caller cannot choose them. It
// skips a store that keeps no principals.
func testObjectName(t *testing.T, ts TestStore) {
	t.Helper()

	principals, ok := ts.Store.(principal.Store)
	if !ok {
		t.Skip("the store keeps no principals")
	}

	ns := newNamespace(t, ts.Store)
	home := ns.Name.String()

	createService(t, principals, ns.Fence(), namedService("prn-first", ns.Name))

	e := newEntry(ns.Name, "admin", "req-delete", now())
	if err := principals.DeleteNamespacePrincipal(t.Context(), "prn-first", ns.Fence(), e); err != nil {
		t.Fatalf("delete principal: %v", err)
	}

	about := map[string]string{access.EntryNameKey: "ci-deploy", access.EntryNamespaceKey: home}
	change, success := audit.KindChange, audit.OutcomeSuccess

	for _, tc := range []objectNameCase{
		{about, "principal:prn-first", change, success},
		{about, "principal:prn-first#token:tok-1", change, success},
		{about, "grant:grt-1 principal:prn-first viewer " + home, change, success},
		{about, "grant:grt-1 group:grp-1#member token-manager principal:prn-first", change, success},

		// The caller of a refused request can choose the ID in the object.
		{nil, "principal:prn-first", change, audit.OutcomeDenied},
		{nil, "principal:prn-first", change, audit.OutcomeFailure},
		{nil, "principal:prn-first", audit.KindToolOperation, success},

		// These objects name no service principal of a namespace.
		{nil, "principal:prn-missing", change, success},
		{nil, "principal:", change, success},
		{nil, "Principal:prn-first", change, success},
		{nil, "principal:prn-first ", change, success},
		{nil, "prn-first", change, success},
		{nil, "group:prn-first", change, success},
		{nil, "grant:principal:prn-first", change, success},
		{nil, "grant:grt-1 principal:prn-first", change, success},
	} {
		checkObjectName(t, ts, ns.Fence(), tc)
	}

	// Another namespace never sees the name, also when an entry of it names the
	// principal.
	other := ns
	other.ID, other.Name = namespace.NewID(), "beta"

	if err := ts.Store.CreateNamespace(t.Context(), other); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	for _, object := range []string{"principal:prn-first", "grant:grt-1 principal:prn-first viewer " + other.Name.String()} {
		checkObjectName(t, ts, other.Fence(), objectNameCase{nil, object, change, success})
	}

	check, err := ts.Store.Check(t.Context(), ns.Name)
	if err != nil || !check.Valid {
		t.Fatalf("check = %+v, %v; want a valid chain", check, err)
	}
}

// checkObjectName appends the entry of tc with a forged name and one other
// change, and fails unless the answer and the stored entry hold the other
// change and the name of tc, and no other name.
func checkObjectName(t *testing.T, ts TestStore, fence namespace.Fence, tc objectNameCase) {
	t.Helper()

	e := newEntry(fence.Namespace, "admin", "req-object", now())
	e.Object, e.Kind, e.Outcome = tc.object, tc.kind, tc.outcome
	e.Changes = nil

	for _, key := range []string{"cause", access.EntryNameKey, access.EntryNamespaceKey} {
		e.Changes = append(e.Changes, audit.Change{Key: key, Old: nil, New: "forged", Layer: "", TakesEffect: ""})
	}

	appended := appendEntry(t, ts.Store, fence, e)

	listing, err := ts.Store.List(t.Context(), fence.Namespace, audit.Page{Size: 1, Before: 0})
	if err != nil || len(listing.Entries) != 1 {
		t.Fatalf("list: %d entries, %v", len(listing.Entries), err)
	}

	want := map[string]string{"cause": "forged"}
	maps.Copy(want, tc.want)

	for _, got := range []*audit.Entry{&appended, &listing.Entries[0]} {
		values := map[string]string{}
		for _, c := range got.Changes {
			values[c.Key] = c.New
		}

		if got.Object != tc.object || !maps.Equal(values, want) {
			t.Errorf("%s %s entry of %q holds %v, want %v", tc.outcome, tc.kind, tc.object, values, want)
		}
	}
}
