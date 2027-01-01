package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass/serviceclasstest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/triggertest"
)

// namespaceFences is trigger.Fences over the namespaces of a store.
type namespaceFences struct {
	s *postgres.Store
}

// Fence implements trigger.Fences.
func (f namespaceFences) Fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error) {
	found, err := f.s.GetNamespace(ctx, ns)
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("fence of %s: %w", ns, err)
	}

	return found.Fence(), nil
}

// insertTriggerSQL plants a trigger row. It names the namespace by its name, as
// the queries of the store do.
const insertTriggerSQL = `INSERT INTO triggers (
    namespace_id, id, unit_tool, unit_id, kind, preset, cron, source_namespace, source_tool, source_unit_id, enabled,
    last_saver_subject, last_saver_id, created_at_ms, updated_at_ms, next_slot_ms, paths, run_as_id
) SELECT n.id, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $16, $17, $18 FROM namespaces AS n WHERE n.name = $15`

// setSlotSQL moves the next slot of a trigger, as the time since its save would.
const setSlotSQL = `UPDATE triggers SET next_slot_ms = $1 WHERE id = $2 AND namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = $3)`

// setNextSlot moves the next slot of a trigger with raw SQL.
func setNextSlot(t *testing.T, s *postgres.Store, ns namespace.Name, id trigger.ID, slot time.Time) {
	t.Helper()

	err := s.ExecForTest(t.Context(), setSlotSQL, slot.UnixMilli(), string(id), ns.String())
	if err != nil {
		t.Fatalf("set the next slot of %s: %v", id, err)
	}
}

// plantedSlot returns the next slot of a planted row: an enabled schedule trigger
// needs one, and the table refuses a row without it.
func plantedSlot(r triggerstore.Row) int64 {
	if r.Kind == string(trigger.KindSchedule) && r.Enabled == 1 {
		return 1
	}

	return 0
}

// plantTrigger writes tr with raw SQL. It runs no check of the rules of a
// trigger and no check for a loop.
func plantTrigger(t *testing.T, s *postgres.Store, tr trigger.Trigger) {
	t.Helper()

	r := triggerstore.RowOf(tr, 1)

	err := s.ExecForTest(t.Context(), insertTriggerSQL, r.ID, r.UnitTool, r.UnitID, r.Kind, r.Preset, r.Cron,
		r.SourceNamespace, r.SourceTool, r.SourceUnitID, r.Enabled, r.LastSaverSubject, r.LastSaverID,
		r.CreatedAtMs, r.UpdatedAtMs, r.Namespace, plantedSlot(r), r.Paths, r.RunAsID)
	if err != nil {
		t.Fatalf("plant trigger %s: %v", tr.ID, err)
	}
}

// liveSources is a trigger.Store that makes the source of a follows trigger a
// live unit in the inventory before each save, as a stack or a workspace is
// when a person saves such a trigger. RemoveSource takes a unit away, as a
// delete does, and the store then stops making it live.
type liveSources struct {
	trigger.Store

	s       *postgres.Store
	removed map[graph.Unit]bool
	mu      sync.Mutex
}

// insertLiveSourceSQL writes the inventory entry of a unit. It names the entry by the unit ID.
const insertLiveSourceSQL = `INSERT INTO inventory (namespace, tool, name, unit_id, display_name, last_changed_ms)
VALUES ($1, $2, $3, $3, $3, 0) ON CONFLICT DO NOTHING`

// deleteLiveSourceSQL removes the inventory entry of a unit, as a delete does.
const deleteLiveSourceSQL = `DELETE FROM inventory WHERE namespace = $1 AND tool = $2 AND unit_id = $3`

// Put implements trigger.Store.
func (l *liveSources) Put(ctx context.Context, tr trigger.Trigger, fence namespace.Fence, e audit.Entry) error {
	// A source with no ID or in another namespace is invalid, and the store refuses it first.
	if tr.Kind == trigger.KindFollows && tr.Source.ID != "" && tr.Source.Namespace == tr.Unit.Namespace {
		l.mu.Lock()
		gone := l.removed[tr.Source]
		l.mu.Unlock()

		if !gone {
			err := l.s.ExecForTest(ctx, insertLiveSourceSQL, tr.Source.Namespace.String(), tr.Source.Tool, tr.Source.ID)
			if err != nil {
				return fmt.Errorf("make source live: %w", err)
			}
		}
	}

	return l.Store.Put(ctx, tr, fence, e)
}

// RemoveSource takes the unit u out of the inventory.
func (l *liveSources) RemoveSource(t *testing.T, u graph.Unit) {
	t.Helper()

	l.mu.Lock()
	l.removed[u] = true
	l.mu.Unlock()

	err := l.s.ExecForTest(t.Context(), deleteLiveSourceSQL, u.Namespace.String(), u.Tool, u.ID)
	if err != nil {
		t.Fatalf("remove source %s: %v", u.ID, err)
	}
}

func newLiveSources(s *postgres.Store) *liveSources {
	return &liveSources{Store: s.Triggers(), s: s, removed: map[graph.Unit]bool{}, mu: sync.Mutex{}}
}

func triggerHarness(base string) triggertest.Factory {
	return func(t *testing.T, starter trigger.Starter) triggertest.Harness {
		t.Helper()

		s := open(t, base)
		doubles := triggertest.NewDoubles()
		live := newLiveSources(s)

		dispatcher, err := doubles.Dispatcher(live, starter, namespaceFences{s: s})
		if err != nil {
			t.Fatalf("dispatcher: %v", err)
		}

		return triggertest.Harness{
			Store:        live,
			RemoveSource: live.RemoveSource,
			Dispatcher:   dispatcher,
			Doubles:      doubles,
			Now: func(t *testing.T) time.Time {
				t.Helper()

				now, err := s.DatabaseNow(t.Context())
				if err != nil {
					t.Fatalf("read the clock of the store: %v", err)
				}

				return now
			},
			Namespace: func(t *testing.T, name string) namespace.Fence {
				t.Helper()

				return ensureNamespace(t, s, namespace.Name(name))
			},
			Audited: func(t *testing.T, ns string) int {
				t.Helper()

				return len(allAuditEntries(t, s, namespace.Name(ns)))
			},
			LastAudit: func(t *testing.T, ns string) audit.Entry {
				t.Helper()

				entries := allAuditEntries(t, s, namespace.Name(ns))
				if len(entries) == 0 {
					t.Fatalf("no audit entries in %s", ns)
				}

				return entries[len(entries)-1]
			},
			SetNextSlot: func(t *testing.T, ns namespace.Name, id trigger.ID, slot time.Time) {
				t.Helper()

				setNextSlot(t, s, ns, id, slot)
			},
			StoreRaw: func(t *testing.T, tr trigger.Trigger) {
				t.Helper()

				plantTrigger(t, s, tr)
			},
			Classify: func(t *testing.T, principalID string) {
				t.Helper()

				for _, statement := range serviceclasstest.ClassifiedSQL(principalID) {
					if err := s.ExecForTest(t.Context(), statement); err != nil {
						t.Fatalf("classify %s: %v", principalID, err)
					}
				}
			},
			Limits: s.TriggerLimits(),
			SetLimit: func(t *testing.T, key, value string) {
				t.Helper()

				setSetting(t, s, key, value)
			},
		}
	}
}

func TestClaimDueCounts(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL test database not configured")
	}
	var noSource graph.Unit

	tr := triggerOf("s1", trigger.KindSchedule, graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "b"}, noSource)
	storetest.CheckClaimCounts(t, triggerHarness(base), tr, triggerEntry())
}

func hourlyClaimStore(t *testing.T) (*postgres.Store, namespace.Fence) {
	t.Helper()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL test database not configured")
	}
	s := open(t, base)
	fence := ensureNamespace(t, s, "acme")
	unit := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "b"}
	var noSource graph.Unit
	tr := triggerOf("s1", trigger.KindSchedule, unit, noSource)
	tr.Frequency = trigger.Frequency{Preset: "", Cron: "0 * * * *"}
	putTrigger(t, s.Triggers(), fence, tr)

	return s, fence
}

func TestClaimDueStoredSlot(t *testing.T) {
	t.Parallel()

	s, fence := hourlyClaimStore(t)
	storetest.CheckClaimStoredSlot(t, s.Triggers(), fence, triggerEntry(), storetest.StoredSlotFixture{
		SetSlot: func(slot time.Time) { setNextSlot(t, s, "acme", "s1", slot) },
		Entries: func() []audit.Entry { return allAuditEntries(t, s, "acme") },
	})
}

func TestClaimDueAuditRollback(t *testing.T) {
	t.Parallel()

	s, fence := hourlyClaimStore(t)

	// Claim 01:00 UTC on the first day of the epoch. Only 02:00 (7200000 ms)
	// in the same transaction can trip the audit fault.
	slot := time.UnixMilli(time.Hour.Milliseconds()).UTC()
	setNextSlot(t, s, "acme", "s1", slot)
	const arm = `CREATE FUNCTION refuse_claim() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.namespace = 'acme' AND NEW.action = 'trigger:claim'
    AND EXISTS (SELECT 1 FROM triggers WHERE id = 's1' AND next_slot_ms = 7200000
        AND namespace_id = (SELECT id FROM namespaces WHERE name = NEW.namespace)) THEN
        RAISE EXCEPTION 'audit refused after slot move';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER refuse_claim BEFORE INSERT ON audit_entries
FOR EACH ROW EXECUTE FUNCTION refuse_claim()`
	if err := s.ExecForTest(t.Context(), arm); err != nil {
		t.Fatal(err)
	}

	storetest.CheckClaimRollback(t, s.Triggers(), fence, triggerEntry(), storetest.ClaimFixture{
		Slot:    slot,
		Entries: func() []audit.Entry { return allAuditEntries(t, s, "acme") },
		Disarm:  func() error { return s.ExecForTest(t.Context(), "DROP TRIGGER refuse_claim ON audit_entries") },
	})
}

func TestFollowerDeleteFailures(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL test database not configured")
	}
	s := open(t, base)
	source := makeUnit(t, s, "acme", "pulumi", "web/prod")
	follower := makeUnit(t, s, "acme", "opentofu", "app")
	a := graph.Unit{Namespace: "acme", Tool: "pulumi", ID: source.UnitID()}
	b := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: follower.UnitID()}
	foreign := triggerOf("foreign", trigger.KindFollows, b, a)
	foreign.Source.Namespace = "other"
	plantTrigger(t, s, foreign)
	wrongOwner := triggerOf("owner", trigger.KindFollows, b, a)
	wrongOwner.Unit.Tool = "pulumi"
	plantTrigger(t, s, wrongOwner)
	valid := triggerOf("valid", trigger.KindFollows, b, a)
	storetest.CheckFollowerDeleteFailures(t, s, valid, triggerEntry(), storetest.FollowerFaults{
		// The count does not read this column, so only the list fails.
		BreakList: func() error {
			return s.ExecForTest(t.Context(), "ALTER TABLE triggers RENAME COLUMN cron TO unavailable_cron")
		},
		BreakRead: func() error {
			return s.ExecForTest(t.Context(), "ALTER TABLE triggers RENAME TO unavailable_triggers")
		},
	})
}

func TestFollowerPutDeleteRace(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL test database not configured")
	}
	s := open(t, base)
	ensureNamespace(t, s, "acme")
	storetest.CheckFollowerPutDeleteRace(t, s, "acme", triggerEntry())
}

func TestSchedulePoolDeletion(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skip("PostgreSQL unavailable")
	}
	h := triggerHarness(base)(t, triggertest.NewRecorder())
	live, ok := h.Store.(*liveSources)
	if !ok {
		t.Fatal("expected live sources")
	}
	triggertest.CheckSchedulePoolDeletion(t, h, live.s.Runners())
}

func TestTriggerConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	triggertest.Run(t, triggerHarness(base))
}

// corruptTriggerRow is one change of a stored row, and the ID of the row.
type corruptTriggerRow struct {
	name   string
	update string
	args   []any
	id     trigger.ID
}

// corruptTriggerRows lists the changes that make a stored trigger fail the rules
// of a trigger. Each one changes the row of the trigger s1 (a schedule trigger
// with a preset) or f1 (a trigger that follows a).
func corruptTriggerRows() []corruptTriggerRow {
	return []corruptTriggerRow{
		{"unknown preset", `UPDATE triggers SET preset = 'yearly' WHERE id = 's1'`, nil, "s1"},
		{"preset and cron", `UPDATE triggers SET cron = '0 6 * * *' WHERE id = 's1'`, nil, "s1"},
		{"no frequency", `UPDATE triggers SET preset = '' WHERE id = 's1'`, nil, "s1"},
		{
			"cron with a newline",
			`UPDATE triggers SET preset = '', cron = $1 WHERE id = 's1'`,
			[]any{"0 6 * * *\n"},
			"s1",
		},
		{"cron too fast", `UPDATE triggers SET preset = '', cron = '*/5 * * * *' WHERE id = 's1'`, nil, "s1"},
		{
			"source on a schedule trigger",
			`UPDATE triggers SET source_namespace = 'acme', source_tool = 'opentofu', source_unit_id = 'a' WHERE id = 's1'`,
			nil,
			"s1",
		},
		{"empty saver", `UPDATE triggers SET last_saver_subject = '' WHERE id = 's1'`, nil, "s1"},
		{"empty saver ID", `UPDATE triggers SET last_saver_id = '' WHERE id = 's1'`, nil, "s1"},
		{
			"saver is a service principal",
			`UPDATE triggers SET last_saver_subject = 'system:namespace-service:acme' WHERE id = 's1'`, nil, "s1",
		},
		{
			"saver with a newline",
			`UPDATE triggers SET last_saver_subject = $1 WHERE id = 's1'`,
			[]any{"user:ada\nx"},
			"s1",
		},
		{"source in another namespace", `UPDATE triggers SET source_namespace = 'other' WHERE id = 'f1'`, nil, "f1"},
		{
			"no source",
			`UPDATE triggers SET source_namespace = '', source_tool = '', source_unit_id = '' WHERE id = 'f1'`,
			nil,
			"f1",
		},
		{
			"frequency on a follows trigger",
			`UPDATE triggers SET preset = 'daily' WHERE id = 'f1'`, nil, "f1",
		},
		{
			"source is the unit itself",
			`UPDATE triggers SET source_tool = 'opentofu', source_unit_id = 'b' WHERE id = 'f1'`, nil, "f1",
		},
	}
}

// TestTriggerCorruptRowIsNotServed plants each corrupt value in a stored row and
// checks that Get and List never serve the row.
func TestTriggerCorruptRowIsNotServed(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	for _, tc := range corruptTriggerRows() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkCorruptRow(t, openWithConnectBudget(t, base), tc)
		})
	}
}

// openWithConnectBudget returns a store in a fresh schema with a longer
// connect budget than the default 5 seconds, so a loaded runner does not fail
// the open. The test does not depend on the connect time.
func openWithConnectBudget(tb testing.TB, base string) *postgres.Store {
	tb.Helper()

	schemaURL := isolatedURL(tb, base)

	u, err := url.Parse(schemaURL)
	if err != nil {
		tb.Fatalf("parse the database URL: %v", err)
	}

	values := u.Query()
	values.Set("connect_timeout", "60")
	u.RawQuery = values.Encode()

	return openURL(tb, u.String())
}

// checkCorruptRow stores the triggers s1 and f1, changes one row with tc, and
// reads the rows back.
func checkCorruptRow(t *testing.T, s *postgres.Store, tc corruptTriggerRow) {
	t.Helper()

	store := newLiveSources(s)
	fence := ensureNamespace(t, s, "acme")
	a := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "a"}
	b := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "b"}

	putTrigger(t, store, fence, triggerOf("s1", trigger.KindSchedule, b, a))
	putTrigger(t, store, fence, triggerOf("f1", trigger.KindFollows, b, a))

	if err := s.ExecForTest(t.Context(), tc.update, tc.args...); err != nil {
		t.Fatalf("change the row: %v", err)
	}

	_, err := store.Get(t.Context(), "acme", tc.id)
	if !errors.Is(err, triggerstore.ErrCorrupt) || !errors.Is(err, trigger.ErrInvalid) {
		t.Errorf("get = %v, want ErrCorrupt and ErrInvalid", err)
	}

	list, err := store.List(t.Context(), b)
	if !errors.Is(err, triggerstore.ErrCorrupt) || len(list) != 0 {
		t.Errorf("list = %v, %v; want ErrCorrupt and no trigger", list, err)
	}

	// The dispatcher refuses a follower row that does not validate, so the read
	// serves such a row only to be refused there.
	followers, err := store.Followers(t.Context(), a)
	if err != nil {
		t.Fatalf("followers: %v", err)
	}

	for i := range followers {
		if followers[i].ID == tc.id && followers[i].Validate() == nil {
			t.Errorf("followers served %s, which validates", tc.id)
		}
	}
}

// TestTriggerPutIgnoresACorruptFollowsRow checks that a save does not fail on a
// follows row that cannot be read, that the row takes no part in the loop check
// because it starts no plan, and that a delete removes the row.
func TestTriggerPutIgnoresACorruptFollowsRow(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	s := open(t, base)
	store := newLiveSources(s)
	fence := ensureNamespace(t, s, "acme")
	a, b, c := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "a"},
		graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "b"},
		graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "c"}

	putTrigger(t, store, fence, triggerOf("f1", trigger.KindFollows, b, a))

	if err := s.ExecForTest(t.Context(), `UPDATE triggers SET last_saver_subject = '' WHERE id = 'f1'`); err != nil {
		t.Fatalf("change the row: %v", err)
	}

	// The row is no edge: c follows b, and b follows a only through the bad row.
	putTrigger(t, store, fence, triggerOf("f2", trigger.KindFollows, c, b))

	// Get and List still fail closed for the row, and Stored serves it.
	if _, err := store.Get(t.Context(), "acme", "f1"); !errors.Is(err, triggerstore.ErrCorrupt) {
		t.Fatalf("get = %v, want ErrCorrupt", err)
	}

	if _, err := store.Stored(t.Context(), "acme", "f1"); err != nil {
		t.Fatalf("stored: %v", err)
	}

	// A delete removes the bad row, so an operator can clean up.
	if err := store.Delete(t.Context(), "acme", "f1", fence, triggerEntry()); err != nil {
		t.Fatalf("delete of a corrupt row: %v", err)
	}

	if _, err := store.Stored(t.Context(), "acme", "f1"); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatalf("stored after the delete = %v, want ErrNotFound", err)
	}
}

// TestTriggerRowsMatchTheMigration checks that the CHECK constraints refuse a
// kind and an enabled flag that the rules do not know.
func TestTriggerRowsMatchTheMigration(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	s := open(t, base)
	store := newLiveSources(s)
	fence := ensureNamespace(t, s, "acme")

	putTrigger(t, store, fence, triggerOf("s1", trigger.KindSchedule,
		graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "b"}, graph.Unit{Namespace: "", Tool: "", ID: ""}))

	for _, update := range []string{
		`UPDATE triggers SET kind = 'manual'`,
		`UPDATE triggers SET enabled = 2`,
		`UPDATE triggers SET enabled = -1`,
	} {
		if err := s.ExecForTest(t.Context(), update); err == nil {
			t.Errorf("%s: the database accepted it", update)
		}
	}
}

// setSetting writes value as the installation setting key with raw SQL, with
// no check of the value, as a restore of another version could.
func setSetting(t *testing.T, s *postgres.Store, key, value string) {
	t.Helper()

	err := s.ExecForTest(t.Context(), `INSERT INTO settings (scope_id, key, value, updated_at_ms)
VALUES ($1, $2, $3, 1) ON CONFLICT (scope_id, key) DO UPDATE SET value = excluded.value`,
		string(audit.ServerScope), key, value)
	if err != nil {
		t.Fatalf("set setting %s: %v", key, err)
	}
}
