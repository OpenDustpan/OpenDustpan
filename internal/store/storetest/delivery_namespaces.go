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
	Read func(context.Context, namespace.ID, int) ([]triggerstore.DueNamespace, error)
	At   func(namespace.ID, int, int64) ([]triggerstore.DueNamespace, error)
}

// Check checks rotation across namespaces, including a busy namespace.
func (f DueNamespaces) Check(t *testing.T) {
	t.Helper()
	f.checkInputs(t)
	f.Seed(`INSERT INTO namespaces(name,primary_installation,failover_version,created_at_ms,id)
 VALUES ('zulu','home',1,1,'ns-A'),('mid','home',1,1,'ns-a'),
 ('alpha','home',1,1,'ns-b'),('empty','home',1,1,'ns-c'),('later','home',1,1,'ns-d')`)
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
 UNION ALL SELECT 'empty','pending',1) AS candidates`)
	f.checkRotation(t)
	f.checkNames(t)
}

func (f DueNamespaces) checkInputs(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		after namespace.ID
		limit int
		want  error
	}{
		{"", 0, namespace.ErrInvalidPage},
		{"", -1, namespace.ErrInvalidPage},
		{"", 1002, namespace.ErrInvalidPage},
		{"ns-private/canary", 1, namespace.ErrInvalidID},
		{"", 1, namespace.ErrUnavailable},
	} {
		got, err := f.Read(ctx, tc.after, tc.limit)
		if err == nil || !errors.Is(err, tc.want) || err.Error() != tc.want.Error() || got != nil {
			t.Fatal("unexpected page or error on invalid or failed read")
		}
	}
}

func (f DueNamespaces) checkRotation(t *testing.T) {
	t.Helper()
	a := triggerstore.DueNamespace{ID: "ns-A", Name: "zulu"}
	b := triggerstore.DueNamespace{ID: "ns-a", Name: "mid"}
	c := triggerstore.DueNamespace{ID: "ns-b", Name: "alpha"}
	const pageSize = 1001
	current, err := f.Read(t.Context(), "", pageSize)
	if err != nil || !slices.Equal(current, []triggerstore.DueNamespace{a, b, c}) {
		t.Fatal("expected exactly the three namespaces due at store time")
	}
	for _, tc := range []struct {
		after namespace.ID
		limit int
		now   int64
		want  []triggerstore.DueNamespace
	}{
		{"", 2, 0, nil},
		{"", 2, 99, []triggerstore.DueNamespace{a, c}},
		{"", 2, 100, []triggerstore.DueNamespace{a, b}},
		{a.ID, 2, 100, []triggerstore.DueNamespace{b, c}},
		{b.ID, 2, 100, []triggerstore.DueNamespace{c, a}},
		{c.ID, 1, 100, []triggerstore.DueNamespace{a}},
		{"ns-Z", 3, 100, []triggerstore.DueNamespace{b, c, a}},
		{"ns-z", 4, 100, []triggerstore.DueNamespace{a, b, c}},
		{b.ID, pageSize, 100, []triggerstore.DueNamespace{c, a, b}},
	} {
		got, readErr := f.At(tc.after, tc.limit, tc.now)
		if readErr != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("after %q limit %d at %d: %v, %v, want %v", tc.after, tc.limit, tc.now, got, readErr, tc.want)
		}
	}
}

func (f DueNamespaces) checkNames(t *testing.T) {
	t.Helper()
	f.Seed("UPDATE namespaces SET name='renamed' WHERE id='ns-b'")
	f.Seed(`INSERT INTO namespaces(name,primary_installation,failover_version,created_at_ms,id)
 VALUES ('alpha','home',1,1,'ns-other')`)
	got, err := f.Read(t.Context(), "ns-a", 1)
	if err != nil || len(got) != 1 || got[0].ID != "ns-b" || got[0].Name != "renamed" {
		t.Fatal("expected current name by stable ID")
	}
	f.Seed("UPDATE namespaces SET name='private/canary' WHERE id='ns-b'")
	f.wantInvalid(t, namespace.ErrInvalidName)
	f.Seed("UPDATE namespaces SET name='renamed', id='ns-b/canary' WHERE id='ns-b'")
	f.Seed("UPDATE follows_deliveries SET namespace_id='ns-b/canary' WHERE namespace_id='ns-b'")
	f.wantInvalid(t, namespace.ErrInvalidID)
	f.Seed("DROP TABLE follows_deliveries")
	f.wantInvalid(t, namespace.ErrUnavailable)
}

func (f DueNamespaces) wantInvalid(t *testing.T, want error) {
	t.Helper()
	const pageSize = 4
	got, err := f.Read(t.Context(), "", pageSize)
	if err == nil || !errors.Is(err, want) || err.Error() != want.Error() || got != nil {
		t.Fatal("failed page exposed a partial result or an unexpected error")
	}
}
