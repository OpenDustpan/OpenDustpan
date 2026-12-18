package postgres_test

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

type pageTrace struct{}

type pageStatements struct{}

func (pageTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if statements, ok := ctx.Value(pageStatements{}).(*[]string); ok {
		*statements = append(*statements, data.SQL)
	}
	return ctx
}

func (pageTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestQueryUnitsLabelsOneStatement(t *testing.T) {
	t.Parallel()

	s, err := postgres.Open(t.Context(), isolatedURL(t, baseURL(t)), postgres.WithQueryTracer(pageTrace{}))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(s.Close)
	fence := contextNamespace(t, s, "acme")
	labels := map[string]string{"zone": "a", "env": "prod", "team": "blue"}
	createLabelStacks(t, s, fence, labels)

	q := inventory.UnitQuery{
		Namespace: fence.Namespace, After: "", Limit: 2,
		Labels: nil, Units: nil, States: nil, RestrictUnits: false, RestrictStates: false,
	}
	page := readLabelPage(t, s, q)
	if len(page) != 2 || page[0].Labels == nil || len(page[0].Labels) != 0 || !maps.Equal(page[1].Labels, labels) {
		t.Fatal("want an empty label map and all three key-value pairs in unit ID order")
	}

	q.Labels = []inventory.UnitLabel{{Key: "team", Value: "blue"}}
	page = readLabelPage(t, s, q)
	if len(page) != 1 || !maps.Equal(page[0].Labels, labels) {
		t.Fatal("the filter must keep all labels of the matching stack")
	}

	q.RestrictStates = true
	q.States = []inventory.State{inventory.StateLocked}
	if len(readLabelPage(t, s, q)) != 0 {
		t.Fatal("an unlocked stack matched the locked filter")
	}

	target := manuallock.NamespaceTarget(fence.Namespace)
	lock := manuallock.Lock{
		Since:  conformanceInstallTime().Add(time.Second),
		Target: target,
		Holder: "alice",
		Reason: "freeze",
	}
	entry := lockEntry(fence.Namespace, target)
	entry.At = lock.Since
	if err := s.PutLock(t.Context(), lock, fence, entry); err != nil {
		t.Fatalf("lock namespace: %v", err)
	}

	page = readLabelPage(t, s, q)
	if len(page) != 1 || !maps.Equal(page[0].Labels, labels) {
		t.Fatal("the namespace lock must keep the matching stack and its labels")
	}
}

func readLabelPage(t *testing.T, s *postgres.Store, q inventory.UnitQuery) []inventory.Entry {
	t.Helper()
	var statements []string
	ctx := context.WithValue(t.Context(), pageStatements{}, &statements)
	page, err := s.QueryUnits(ctx, q)
	if err != nil {
		t.Fatalf("query units: %v", err)
	}
	if len(statements) != 1 {
		t.Fatalf("got %d statements, want one", len(statements))
	}
	// A map cannot show the order in which the database paired keys and values.
	sql := strings.ToLower(statements[0])
	for _, column := range []string{"label_key", "label_value"} {
		if !strings.Contains(sql, "array_agg(l."+column+" order by l.label_key)") {
			t.Errorf("%s must be aggregated in label key order", column)
		}
	}
	return page
}

func createLabelStacks(t *testing.T, s *postgres.Store, fence namespace.Fence, labels map[string]string) {
	t.Helper()

	now := conformanceInstallTime()
	for name, tags := range map[string]map[string]string{"empty": {}, "labeled": labels} {
		st := stack.Stack{
			NamespaceID: "", CreatedAt: now, UpdatedAt: now, Tags: tags,
			Ref: stack.Ref{Namespace: fence.Namespace, Project: "infra", Stack: stack.Name(name)},
			ID:  stack.ID("stk-" + name), Version: 0,
		}
		if err := s.CreateStack(t.Context(), st, fence); err != nil {
			t.Fatalf("create stack: %v", err)
		}
	}
}

// A damaged label can name a live unit in another namespace. Check the
// returned labels and each filter position independently of the HTTP filter.
func TestQueryUnitsIgnoresForeignLabels(t *testing.T) {
	t.Parallel()

	s := open(t, baseURL(t))
	fence := contextNamespace(t, s, "acme")
	other := contextNamespace(t, s, "other")
	createLabelStacks(t, s, fence, map[string]string{"team": "blue", "zone": "west"})

	result, err := postgres.Pool(s).Exec(t.Context(),
		`UPDATE inventory_labels SET namespace = $1 WHERE unit_id = $2 AND label_key = $3`,
		other.Namespace.String(), "stk-labeled", "zone")
	if err != nil || result.RowsAffected() != 1 {
		t.Fatal("could not move one label to the other namespace")
	}

	local := inventory.UnitLabel{Key: "team", Value: "blue"}
	foreign := inventory.UnitLabel{Key: "zone", Value: "west"}
	q := inventory.UnitQuery{
		Namespace: fence.Namespace, After: "", Limit: 2,
		Labels: []inventory.UnitLabel{local}, Units: nil, States: nil, RestrictUnits: false, RestrictStates: false,
	}
	page, err := s.QueryUnits(t.Context(), q)
	if err != nil || len(page) != 1 || !maps.Equal(page[0].Labels, map[string]string{"team": "blue"}) {
		t.Fatal("want only the label of the local namespace")
	}

	for i, labels := range [][]inventory.UnitLabel{{foreign}, {local, foreign}} {
		q.Labels = labels
		page, err = s.QueryUnits(t.Context(), q)
		if err != nil || len(page) != 0 {
			t.Errorf("foreign label at index %d: want an empty page without an error", i)
		}
	}
}
