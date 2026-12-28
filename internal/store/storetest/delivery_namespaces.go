package storetest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// DueNamespaces exercises the private reader and its query at a fixed time.
type DueNamespaces struct {
	Seed func(string, ...any)
	Read func(context.Context, triggerstore.DueRound) (triggerstore.DuePage, error)
	At   func(triggerstore.DueRound, int64) (triggerstore.DuePage, error)
}

const (
	dueHome     = "home"
	dueLast     = "ns-b"
	overDuePage = 1002
)

func dueRound(after triggerstore.DueCursor, limit int) triggerstore.DueRound {
	return triggerstore.DueRound{Home: dueHome, After: after, Limit: limit}
}

// Check checks rotation across namespaces, including a busy namespace.
func (f DueNamespaces) Check(t *testing.T) {
	t.Helper()
	f.checkInputs(t)
	f.Seed(`INSERT INTO namespaces(name,primary_installation,failover_version,created_at_ms,id)
 VALUES ('zulu','home',1,1,'ns-A'),('mid','home',1,1,'ns-a'),
 ('alpha','home',1,1,'ns-b'),('empty','home',1,1,'ns-c'),('later','home',1,1,'ns-d'),('away','other-home',1,1,'ns-aa')`)
	f.Seed(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<1000)
 INSERT INTO follows_deliveries
 SELECT 'ns-A','hot','src','v'||i,'target','user','pending','','',0,'','','',1,0,0,1,'',0,0 FROM seq`)
	// Neither an orphan nor a row that holds a namespace name instead of its ID
	// belongs to the namespace currently using that name.
	f.Seed(`INSERT INTO follows_deliveries
 SELECT ns,'invalid trigger','src','v','target','user',kind,'','',0,'','','',1,0,0,due,'',0,0
 FROM (SELECT 'ns-a' AS ns,'pending' AS kind,100 AS due
 UNION ALL SELECT 'ns-b','pending',99
 UNION ALL SELECT 'ns-c','expired',1
 UNION ALL SELECT 'ns-d','pending',9223372036854775807
 UNION ALL SELECT 'ns-gone','pending',1
 UNION ALL SELECT 'ns-aa','pending',1
 UNION ALL SELECT 'empty','pending',1) AS candidates`)
	f.checkRotation(t)
	f.checkNames(t)
}

func (f DueNamespaces) checkInputs(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		round triggerstore.DueRound
		want  error
	}{
		{dueRound("", 0), namespace.ErrInvalidPage},
		{dueRound("", -1), namespace.ErrInvalidPage},
		{dueRound("", overDuePage), namespace.ErrInvalidPage},
		{triggerstore.DueRound{Home: "", After: "", Limit: 1}, namespace.ErrInvalidInstallationName},
		{triggerstore.DueRound{Home: "private/canary", After: "", Limit: 1}, namespace.ErrInvalidInstallationName},
		{dueRound("", 1), namespace.ErrUnavailable},
	} {
		got, err := f.Read(ctx, tc.round)
		if err == nil || !errors.Is(err, tc.want) || err.Error() != tc.want.Error() || !emptyDuePage(got) {
			t.Fatal("unexpected page or error on invalid or failed read")
		}
	}
}

func emptyDuePage(p triggerstore.DuePage) bool {
	return len(p.Namespaces) == 0 && p.Damaged == 0 && p.Next == ""
}

func (f DueNamespaces) checkRotation(t *testing.T) {
	t.Helper()
	a := triggerstore.DueNamespace{ID: "ns-A", Name: "zulu"}
	b := triggerstore.DueNamespace{ID: "ns-a", Name: "mid"}
	c := triggerstore.DueNamespace{ID: dueLast, Name: "alpha"}
	const pageSize = 1001
	current, err := f.Read(t.Context(), dueRound("", pageSize))
	if err != nil || !slices.Equal(current.Namespaces, []triggerstore.DueNamespace{a, b, c}) {
		t.Fatal("expected exactly the three namespaces due at store time")
	}
	for _, tc := range []struct {
		after triggerstore.DueCursor
		limit int
		now   int64
		want  []triggerstore.DueNamespace
	}{
		{"", 2, 0, nil},
		{"", 2, 99, []triggerstore.DueNamespace{a, c}},
		{"", 2, 100, []triggerstore.DueNamespace{a, b}},
		{triggerstore.DueCursor(a.ID), 2, 100, []triggerstore.DueNamespace{b, c}},
		{triggerstore.DueCursor(b.ID), 2, 100, []triggerstore.DueNamespace{c, a}},
		{triggerstore.DueCursor(c.ID), 1, 100, []triggerstore.DueNamespace{a}},
		{"ns-Z", 3, 100, []triggerstore.DueNamespace{b, c, a}},
		{"ns-z", 4, 100, []triggerstore.DueNamespace{a, b, c}},
		{triggerstore.DueCursor(b.ID), pageSize, 100, []triggerstore.DueNamespace{c, a, b}},
	} {
		got, readErr := f.At(dueRound(tc.after, tc.limit), tc.now)
		var next triggerstore.DueCursor
		if n := len(tc.want); n > 0 {
			next = triggerstore.DueCursor(tc.want[n-1].ID)
		}
		if readErr != nil || !slices.Equal(got.Namespaces, tc.want) || got.Damaged != 0 || got.Next != next {
			t.Fatalf("after %q limit %d at %d: %v, %v, want %v", tc.after, tc.limit, tc.now, got, readErr, tc.want)
		}
	}
}

func (f DueNamespaces) checkNames(t *testing.T) {
	t.Helper()
	f.Seed("UPDATE namespaces SET name='renamed' WHERE id='ns-b'")
	f.Seed(`INSERT INTO namespaces(name,primary_installation,failover_version,created_at_ms,id)
 VALUES ('alpha','home',1,1,'ns-other')`)
	got, err := f.Read(t.Context(), dueRound("ns-a", 1))
	renamed := []triggerstore.DueNamespace{{ID: dueLast, Name: "renamed"}}
	if err != nil || !slices.Equal(got.Namespaces, renamed) {
		t.Fatal("expected current name by stable ID")
	}
	f.Seed("UPDATE namespaces SET name='private/canary' WHERE id='ns-a'")
	f.wantDamaged(t, "ns-a")
	f.Seed("UPDATE namespaces SET name='mid', id='ns-a/canary' WHERE id='ns-a'")
	f.Seed("UPDATE follows_deliveries SET namespace_id='ns-a/canary' WHERE namespace_id='ns-a'")
	f.wantDamaged(t, "ns-a/canary")
	f.Seed("DROP TABLE follows_deliveries")
	const pageSize = 4
	got, err = f.Read(t.Context(), dueRound("", pageSize))
	if err == nil || !errors.Is(err, namespace.ErrUnavailable) || err.Error() != namespace.ErrUnavailable.Error() ||
		!emptyDuePage(got) {
		t.Fatal("failed page exposed a partial result or an unexpected error")
	}
}

// wantDamaged expects a count for the damaged namespace, and a turn for the
// namespaces before and after it, also when the damaged one fills a page.
func (f DueNamespaces) wantDamaged(t *testing.T, damaged triggerstore.DueCursor) {
	t.Helper()
	const pageSize = 4
	first := triggerstore.DueNamespace{ID: "ns-A", Name: "zulu"}
	last := triggerstore.DueNamespace{ID: dueLast, Name: "renamed"}
	page, err := f.Read(t.Context(), dueRound("", pageSize))
	if err != nil || page.Damaged != 1 || page.Next != dueLast ||
		!slices.Equal(page.Namespaces, []triggerstore.DueNamespace{first, last}) {
		t.Fatal("a damaged namespace stopped the round or has no count")
	}
	page, err = f.Read(t.Context(), dueRound("ns-A", 1))
	if err != nil || page.Damaged != 1 || page.Next != damaged || len(page.Namespaces) != 0 {
		t.Fatal("expected a page with the damaged namespace only")
	}
	page, err = f.Read(t.Context(), dueRound(page.Next, 1))
	if err != nil || !slices.Equal(page.Namespaces, []triggerstore.DueNamespace{last}) {
		t.Fatal("the round did not move past the damaged namespace")
	}
}
