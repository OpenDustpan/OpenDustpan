package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// The errors that the fakes of the record prune tests return.
var (
	errRetentionScope = errors.New("retention scope is not the installation")
	errRetentionKey   = errors.New("retention key is not the retention key")
	errSettingRead    = errors.New("setting read fails")
	errPruneFails     = errors.New("prune fails")
)

// pruneNow returns the clock of the record prune tests.
func pruneNow() time.Time {
	return time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)
}

// openRecordPruneStore returns a SQLite store with an empty namespace table.
func openRecordPruneStore(t *testing.T) *sqlite.Store {
	t.Helper()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	return st
}

// createPruneNamespace creates one namespace in st.
func createPruneNamespace(t *testing.T, st *sqlite.Store, name namespace.Name) namespace.Namespace {
	t.Helper()

	svc, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	ns, err := svc.Create(t.Context(), name)
	if err != nil {
		t.Fatalf("create namespace %s: %v", name, err)
	}

	return ns
}

// putPruneRecord stores one record of point at at, and returns its ID.
func putPruneRecord(
	t *testing.T, st *sqlite.Store, ns namespace.Namespace, point gate.DecisionPoint, at time.Time,
) gate.RecordID {
	t.Helper()

	r := pruneRecord(gate.NewRecordID(), ns.Name, point, at)
	if err := st.Records().Put(t.Context(), r, ns.Fence()); err != nil {
		t.Fatalf("put record: %v", err)
	}

	return r.ID
}

// pruneRecord returns a record of the point of ns at time at with the ID id.
func pruneRecord(id gate.RecordID, ns namespace.Name, point gate.DecisionPoint, at time.Time) gate.Record {
	return gate.Record{
		SubjectID:      "",
		ID:             id,
		Point:          point,
		Change:         gate.ChangeRef{Kind: gate.ChangeStateWrite, ID: ""},
		Namespace:      ns,
		At:             at,
		Subject:        "",
		Schema:         gate.SchemaVersion{Subject: "", Major: 0, Minor: 0},
		PathSets:       nil,
		Units:          nil,
		Requirements:   nil,
		Warnings:       nil,
		AutoApply:      false,
		Controls:       nil,
		BreakGlass:     "",
		Result:         "",
		OnlyGateErrors: false, Access: nil,
		Action: "",
		Count:  0,
		LastAt: time.Time{},
	}
}

// pruneEntriesOf returns the audit entries of ns, newest first.
func pruneEntriesOf(t *testing.T, st *sqlite.Store, ns namespace.Name) []audit.Entry {
	t.Helper()

	list, err := st.List(t.Context(), ns, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries of %s: %v", ns, err)
	}

	return list.Entries
}

// changeNew returns the new value of the change key of e.
func changeNew(e audit.Entry, key string) string {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New
		}
	}

	return ""
}

// wantPruneEntry checks the entry of one batch.
func wantPruneEntry(t *testing.T, e audit.Entry, ns namespace.Name, count int) {
	t.Helper()

	if e.Namespace != ns {
		t.Fatalf("entry scope = %q, want %q", e.Namespace, ns)
	}

	if e.Subject != history.ServerSubject {
		t.Fatalf("entry subject = %q, want %q", e.Subject, history.ServerSubject)
	}

	if e.Action != "decision-record.pruned" {
		t.Fatalf("entry action = %q, want decision-record.pruned", e.Action)
	}

	if e.Object != "decision-records" {
		t.Fatalf("entry object = %q, want decision-records", e.Object)
	}

	if e.PrincipalKind != audit.PrincipalKindService {
		t.Fatalf("entry principal kind = %q, want service", e.PrincipalKind)
	}

	if got := changeNew(e, "namespace"); got != ns.String() {
		t.Fatalf("entry namespace change = %q, want %q", got, ns)
	}

	if got := changeNew(e, "pruned"); got != strconv.Itoa(count) {
		t.Fatalf("entry pruned change = %q, want %d", got, count)
	}

	if !strings.Contains(e.Reason, "24") {
		t.Fatalf("entry reason = %q, want the period in hours", e.Reason)
	}
}

// retentionItem returns the item of the retention setting with the value.
func retentionItem(value string) setting.Item {
	return setting.Item{
		Key: gate.RetentionKey, Level: setting.LevelInstallation, Kind: setting.KindInt, Value: value,
		Default: "0", Source: setting.SourceDatabase, Locked: false, LockedBy: "",
		DatabaseValue: "", HasDatabaseValue: false, Ignored: "", Shadowed: false, Apply: setting.ApplyLive,
		Secret: false, Set: true, Database: true, ReducesSecurity: true, Doc: "",
	}
}

// fakeRecordRetention is the reader of the retention setting of a test.
type fakeRecordRetention struct {
	item  setting.Item
	err   error
	calls int
}

// Effective implements recordRetentionReader.
func (f *fakeRecordRetention) Effective(
	_ context.Context, scope setting.Scope, key string,
) (setting.Item, error) {
	f.calls++

	if f.err != nil {
		return setting.Item{}, f.err
	}

	if !scope.IsInstallation() {
		return setting.Item{}, errRetentionScope
	}

	if key != gate.RetentionKey {
		return setting.Item{}, errRetentionKey
	}

	return f.item, nil
}

// newTestRecordPruner returns a pruner over the ports of a test.
func newTestRecordPruner(
	records gate.Records, namespaces namespace.Store, settings recordRetentionReader,
	now func() time.Time, logger *slog.Logger,
) *recordPruner {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &recordPruner{
		records: records, namespaces: namespaces, settings: settings, now: now, logger: logger,
	}
}

// loopRecords answers every probe with a record and every prune with a full
// batch.
type loopRecords struct {
	gate.Records

	batch int
	calls int
}

// Query implements gate.Records.
func (r *loopRecords) Query(
	context.Context, namespace.Name, gate.RecordQuery,
) ([]gate.Record, error) {
	return []gate.Record{pruneRecord("gdr-loop", "", "", time.Time{})}, nil
}

// PruneExpired implements gate.Records.
func (r *loopRecords) PruneExpired(
	context.Context, namespace.Name, gate.PruneRequest, namespace.Fence, audit.Entry,
) ([]gate.RecordID, error) {
	r.calls++

	ids := make([]gate.RecordID, r.batch)
	for i := range ids {
		ids[i] = gate.RecordID(fmt.Sprintf("gdr-%d", i))
	}

	return ids, nil
}

// logHasAttr reports whether one log record carries key with value.
func logHasAttr(records []slog.Record, key, value string) bool {
	for i := range records {
		r := &records[i]

		found := false

		r.Attrs(func(a slog.Attr) bool {
			if a.Key == key && a.Value.String() == value {
				found = true

				return false
			}

			return true
		})

		if found {
			return true
		}
	}

	return false
}

// TestRecordPruneDeletesExpired proves that the run deletes only the expired
// state.write records of each namespace, with one entry for each batch.
func TestRecordPruneDeletesExpired(t *testing.T) {
	t.Parallel()

	st := openRecordPruneStore(t)
	acme := createPruneNamespace(t, st, "acme")
	globex := createPruneNamespace(t, st, "globex")

	cutoff := pruneNow().Add(-24 * time.Hour)
	expiredOne := putPruneRecord(t, st, acme, gate.PointStateWrite, cutoff.Add(-2*time.Hour))
	expiredTwo := putPruneRecord(t, st, acme, gate.PointStateWrite, cutoff.Add(-time.Hour))
	newer := putPruneRecord(t, st, acme, gate.PointStateWrite, cutoff.Add(time.Minute))
	otherPoint := putPruneRecord(t, st, acme, gate.PointChangePlanned, cutoff.Add(-time.Hour))
	otherNamespace := putPruneRecord(t, st, globex, gate.PointStateWrite, cutoff.Add(time.Minute))
	atCutoff := putPruneRecord(t, st, acme, gate.PointStateWrite, cutoff)

	settings := &fakeRecordRetention{item: retentionItem("24"), err: nil, calls: 0}

	res, err := newTestRecordPruner(st.Records(), st, settings, pruneNow, nil).run(t.Context())
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	if res.Deleted != 2 || res.Batches != 1 || res.Namespaces != 2 {
		t.Fatalf("result = %+v, want 2 deleted, 1 batch, 2 namespaces", res)
	}

	for _, id := range []gate.RecordID{expiredOne, expiredTwo} {
		if _, err := st.Records().Get(t.Context(), acme.Name, id); !errors.Is(err, gate.ErrNotFound) {
			t.Fatalf("record %s of acme = %v, want gone", id, err)
		}
	}

	for _, id := range []gate.RecordID{newer, otherPoint, atCutoff} {
		if _, err := st.Records().Get(t.Context(), acme.Name, id); err != nil {
			t.Fatalf("record %s of acme = %v, want kept", id, err)
		}
	}

	if _, err := st.Records().Get(t.Context(), globex.Name, otherNamespace); err != nil {
		t.Fatalf("record %s of globex = %v, want kept", otherNamespace, err)
	}

	acmeEntries := pruneEntriesOf(t, st, acme.Name)
	if len(acmeEntries) != 1 {
		t.Fatalf("entries of acme = %d, want 1", len(acmeEntries))
	}

	wantPruneEntry(t, acmeEntries[0], acme.Name, 2)

	if entries := pruneEntriesOf(t, st, globex.Name); len(entries) != 0 {
		t.Fatalf("entries of globex = %d, want 0", len(entries))
	}
}

// TestRecordPruneKeepForever proves that the setting 0 reads no namespace
// and writes no entry.
func TestRecordPruneKeepForever(t *testing.T) {
	t.Parallel()

	st := openRecordPruneStore(t)
	acme := createPruneNamespace(t, st, "acme")
	id := putPruneRecord(t, st, acme, gate.PointStateWrite, pruneNow().Add(-48*time.Hour))

	settings := &fakeRecordRetention{item: retentionItem("0"), err: nil, calls: 0}

	res, err := newTestRecordPruner(st.Records(), st, settings, pruneNow, nil).run(t.Context())
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	if res.Namespaces != 0 || res.Batches != 0 || res.Deleted != 0 {
		t.Fatalf("result = %+v, want no namespace read and no call", res)
	}

	if _, err := st.Records().Get(t.Context(), acme.Name, id); err != nil {
		t.Fatalf("record = %v, want kept", err)
	}

	if entries := pruneEntriesOf(t, st, acme.Name); len(entries) != 0 {
		t.Fatalf("entries = %d, want 0", len(entries))
	}
}

// TestRecordPruneBatchLoop proves that a backlog above the batch cap stops
// with the stop reason in the log, and that the next run continues.
func TestRecordPruneBatchLoop(t *testing.T) {
	t.Parallel()

	st := openRecordPruneStore(t)
	createPruneNamespace(t, st, "acme")

	records := &loopRecords{Records: nil, batch: gate.MaxPruneBatch, calls: 0}
	handler := &logRecordHandler{mu: sync.Mutex{}, records: nil}
	settings := &fakeRecordRetention{item: retentionItem("24"), err: nil, calls: 0}
	p := newTestRecordPruner(records, st, settings, pruneNow, slog.New(handler))

	res, err := p.run(t.Context())
	if err != nil {
		t.Fatalf("first run: %v", err)
	}

	if records.calls != maxPruneBatchesPerRun {
		t.Fatalf("prune calls = %d, want %d", records.calls, maxPruneBatchesPerRun)
	}

	if res.Batches != maxPruneBatchesPerRun ||
		res.Deleted != int64(maxPruneBatchesPerRun*gate.MaxPruneBatch) ||
		res.StopReason != recordPruneStopMaxBatches {
		t.Fatalf("first result = %+v, want the batch cap", res)
	}

	if !logHasAttr(handler.all(), "stop_reason", recordPruneStopMaxBatches) {
		t.Fatalf("logs = %+v, want stop_reason %q", handler.all(), recordPruneStopMaxBatches)
	}

	if _, err := p.run(t.Context()); err != nil {
		t.Fatalf("second run: %v", err)
	}

	if records.calls != 2*maxPruneBatchesPerRun {
		t.Fatalf("prune calls after the second run = %d, want %d", records.calls, 2*maxPruneBatchesPerRun)
	}
}

// TestRecordPruneHostile sends one hostile value for each guard of the run.
func TestRecordPruneHostile(t *testing.T) {
	t.Parallel()

	t.Run("a stored retention text outside the range", hostileRetentionTexts)
	t.Run("a failing setting reader", hostileSettingReader)
	t.Run("the server scope in the namespace list", hostileServerScope)
	t.Run("a stale fence while another namespace prunes", hostileStaleFence)
	t.Run("a failing prune", hostileFailingPrune)
}

// hostileRetentionTexts proves that a stored retention text outside the
// range fails the run and deletes nothing.
func hostileRetentionTexts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value string
	}{
		{name: "negative", value: "-1"},
		{name: "below the floor", value: "23"},
		{name: "a leading zero", value: "087600"},
		{name: "an exponent", value: "1e3"},
		{name: "empty", value: ""},
		{name: "4000 digits", value: strings.Repeat("8", 4000)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			st := openRecordPruneStore(t)
			acme := createPruneNamespace(t, st, "acme")
			id := putPruneRecord(t, st, acme, gate.PointStateWrite, pruneNow().Add(-48*time.Hour))

			settings := &fakeRecordRetention{item: retentionItem(tt.value), err: nil, calls: 0}

			_, err := newTestRecordPruner(st.Records(), st, settings, pruneNow, nil).run(t.Context())
			if !errors.Is(err, gate.ErrInvalidRetention) {
				t.Fatalf("run = %v, want gate.ErrInvalidRetention", err)
			}

			if _, err := st.Records().Get(t.Context(), acme.Name, id); err != nil {
				t.Fatalf("record = %v, want kept", err)
			}

			if entries := pruneEntriesOf(t, st, acme.Name); len(entries) != 0 {
				t.Fatalf("entries = %d, want 0", len(entries))
			}
		})
	}
}

// hostileSettingReader proves that a failing read of the setting fails the
// run and deletes nothing.
func hostileSettingReader(t *testing.T) {
	t.Parallel()

	st := openRecordPruneStore(t)
	acme := createPruneNamespace(t, st, "acme")
	id := putPruneRecord(t, st, acme, gate.PointStateWrite, pruneNow().Add(-48*time.Hour))

	settings := &fakeRecordRetention{item: retentionItem("0"), err: errSettingRead, calls: 0}

	_, err := newTestRecordPruner(st.Records(), st, settings, pruneNow, nil).run(t.Context())
	if !errors.Is(err, errSettingRead) {
		t.Fatalf("run = %v, want the setting error", err)
	}

	if _, err := st.Records().Get(t.Context(), acme.Name, id); err != nil {
		t.Fatalf("record = %v, want kept", err)
	}

	if entries := pruneEntriesOf(t, st, acme.Name); len(entries) != 0 {
		t.Fatalf("entries = %d, want 0", len(entries))
	}
}

// hostileServerScope proves that the run prunes no namespace with the server
// scope and prunes the other namespaces of the list.
func hostileServerScope(t *testing.T) {
	t.Parallel()

	st := openRecordPruneStore(t)
	acme := createPruneNamespace(t, st, "acme")
	id := putPruneRecord(t, st, acme, gate.PointStateWrite, pruneNow().Add(-48*time.Hour))

	namespaces := &pruneNamespaceList{
		Store: st,
		names: []namespace.Namespace{
			{
				CreatedAt: time.Time{}, ID: "", Name: audit.ServerScope,
				PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false},
				FailoverVersion: 1,
			},
			acme,
		},
	}
	records := &scopeRecordingRecords{Records: st.Records(), calls: nil}
	settings := &fakeRecordRetention{item: retentionItem("24"), err: nil, calls: 0}

	serverBefore := len(pruneEntriesOf(t, st, audit.ServerScope))

	res, err := newTestRecordPruner(records, namespaces, settings, pruneNow, nil).run(t.Context())
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	if !slices.Equal(records.calls, []namespace.Name{acme.Name}) {
		t.Fatalf("prune scopes = %v, want [%s]", records.calls, acme.Name)
	}

	if res.Skipped != 1 || res.Deleted != 1 {
		t.Fatalf("result = %+v, want 1 skipped and 1 deleted", res)
	}

	if _, err := st.Records().Get(t.Context(), acme.Name, id); !errors.Is(err, gate.ErrNotFound) {
		t.Fatalf("acme record = %v, want gone", err)
	}

	if entries := pruneEntriesOf(t, st, audit.ServerScope); len(entries) != serverBefore {
		t.Fatalf("entries of the server scope = %d, want %d, the count before the prune", len(entries), serverBefore)
	}
}

// hostileStaleFence proves that a namespace with a stale fence is skipped
// and that another namespace still prunes.
func hostileStaleFence(t *testing.T) {
	t.Parallel()

	st := openRecordPruneStore(t)
	acme := createPruneNamespace(t, st, "acme")
	globex := createPruneNamespace(t, st, "globex")

	staleFence := acme.Fence()
	acmeID := putPruneRecord(t, st, acme, gate.PointStateWrite, pruneNow().Add(-48*time.Hour))
	globexID := putPruneRecord(t, st, globex, gate.PointStateWrite, pruneNow().Add(-48*time.Hour))

	if _, err := st.BumpFailoverVersions(t.Context()); err != nil {
		t.Fatalf("bump failover versions: %v", err)
	}

	namespaces := &stalePruneNamespaces{Store: st, stale: staleFence}
	settings := &fakeRecordRetention{item: retentionItem("24"), err: nil, calls: 0}

	res, err := newTestRecordPruner(st.Records(), namespaces, settings, pruneNow, nil).run(t.Context())
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	if res.Skipped != 1 || res.Deleted != 1 || res.Batches != 2 {
		t.Fatalf("result = %+v, want 2 batches with 1 skipped and 1 deleted", res)
	}

	if _, err := st.Records().Get(t.Context(), acme.Name, acmeID); err != nil {
		t.Fatalf("fenced record = %v, want kept", err)
	}

	if _, err := st.Records().Get(t.Context(), globex.Name, globexID); !errors.Is(err, gate.ErrNotFound) {
		t.Fatalf("globex record = %v, want gone", err)
	}

	if entries := pruneEntriesOf(t, st, acme.Name); len(entries) != 0 {
		t.Fatalf("entries of the fenced namespace = %d, want 0", len(entries))
	}

	if entries := pruneEntriesOf(t, st, globex.Name); len(entries) != 1 {
		t.Fatalf("entries of globex = %d, want 1", len(entries))
	}
}

// hostileFailingPrune proves that a failing prune deletes nothing and fails
// the run.
func hostileFailingPrune(t *testing.T) {
	t.Parallel()

	st := openRecordPruneStore(t)
	acme := createPruneNamespace(t, st, "acme")
	id := putPruneRecord(t, st, acme, gate.PointStateWrite, pruneNow().Add(-48*time.Hour))

	records := &failingPruneRecords{Records: st.Records(), err: errPruneFails}
	settings := &fakeRecordRetention{item: retentionItem("24"), err: nil, calls: 0}

	_, err := newTestRecordPruner(records, st, settings, pruneNow, nil).run(t.Context())
	if !errors.Is(err, errPruneFails) {
		t.Fatalf("run = %v, want the prune error", err)
	}

	if _, err := st.Records().Get(t.Context(), acme.Name, id); err != nil {
		t.Fatalf("record = %v, want kept", err)
	}

	if entries := pruneEntriesOf(t, st, acme.Name); len(entries) != 0 {
		t.Fatalf("entries = %d, want 0", len(entries))
	}
}

// TestRecordPruneEntryNamesNamespace proves that the entry of each batch
// carries the name of its namespace.
func TestRecordPruneEntryNamesNamespace(t *testing.T) {
	t.Parallel()

	st := openRecordPruneStore(t)
	acme := createPruneNamespace(t, st, "acme")
	globex := createPruneNamespace(t, st, "globex")

	putPruneRecord(t, st, acme, gate.PointStateWrite, pruneNow().Add(-48*time.Hour))
	putPruneRecord(t, st, globex, gate.PointStateWrite, pruneNow().Add(-48*time.Hour))

	settings := &fakeRecordRetention{item: retentionItem("24"), err: nil, calls: 0}

	if _, err := newTestRecordPruner(st.Records(), st, settings, pruneNow, nil).run(t.Context()); err != nil {
		t.Fatalf("run: %v", err)
	}

	for _, ns := range []namespace.Namespace{acme, globex} {
		entries := pruneEntriesOf(t, st, ns.Name)
		if len(entries) != 1 {
			t.Fatalf("entries of %s = %d, want 1", ns.Name, len(entries))
		}

		wantPruneEntry(t, entries[0], ns.Name, 1)
	}
}

// TestRecordPruneOneClaim proves that two schedulers on one store run one
// prune for one tick.
func TestRecordPruneOneClaim(t *testing.T) {
	t.Parallel()

	st := openRecordPruneStore(t)
	acme := createPruneNamespace(t, st, "acme")
	putPruneRecord(t, st, acme, gate.PointStateWrite, pruneNow().Add(-48*time.Hour))

	a := testServer(st.DurableOperations(), "a")
	a.recordPrune = newTestRecordPruner(st.Records(), st, &fakeRecordRetention{
		item: retentionItem("24"), err: nil, calls: 0,
	}, pruneNow, nil)
	a.recordPruneEvery = scheduleTestEvery

	b := testServer(st.DurableOperations(), "b")
	b.recordPrune = newTestRecordPruner(st.Records(), st, &fakeRecordRetention{
		item: retentionItem("24"), err: nil, calls: 0,
	}, pruneNow, nil)
	b.recordPruneEvery = scheduleTestEvery

	aPair, bPair := newPair(t, a), newPair(t, b)

	ctx, cancel := context.WithTimeout(t.Context(), scheduleTestDeadline)
	defer cancel()

	var wg sync.WaitGroup

	for _, r := range []func(context.Context){aPair.Sched.Run, aPair.Run.Run, bPair.Sched.Run, bPair.Run.Run} {
		wg.Go(func() { r(ctx) })
	}

	waitForTwoRuns(t, a, kindDecisionRecordPrune)
	cancel()
	wg.Wait()

	checkTickKeysOnce(t, a, kindDecisionRecordPrune)

	wantOneRecordPruned(t, pruneEntriesOf(t, st, acme.Name), listOps(t, a, kindDecisionRecordPrune), acme.Name)
}

// wantOneRecordPruned checks that the entries of the prune runs show that one
// record was pruned one time. A later tick may read the record before the
// first tick commits its delete. It then deletes nothing, and its entry says
// 0. So the check does not count the entries. It needs one entry for the
// record, only entries for 0 records besides it, and at most one entry for each
// run, because each run of a tick writes one entry.
func wantOneRecordPruned(t *testing.T, entries []audit.Entry, ops []durable.Operation, ns namespace.Name) {
	t.Helper()

	if len(entries) > len(ops) {
		t.Fatalf("entries = %d for %d runs, want at most one entry for each run", len(entries), len(ops))
	}

	withRecord := 0

	for i := range entries {
		if changeNew(entries[i], "pruned") == "0" {
			wantPruneEntry(t, entries[i], ns, 0)

			continue
		}

		withRecord++

		wantPruneEntry(t, entries[i], ns, 1)
	}

	if withRecord != 1 {
		t.Fatalf("entries for the one expired record = %d, want 1", withRecord)
	}
}

// pruneNamespaceList lists fixed namespaces.
type pruneNamespaceList struct {
	namespace.Store

	names []namespace.Namespace
}

// ListNamespaces implements namespace.Store.
func (l *pruneNamespaceList) ListNamespaces(context.Context) ([]namespace.Namespace, error) {
	return l.names, nil
}

// stalePruneNamespaces lists one namespace with an old fence.
type stalePruneNamespaces struct {
	namespace.Store

	stale namespace.Fence
}

// ListNamespaces implements namespace.Store.
func (l *stalePruneNamespaces) ListNamespaces(ctx context.Context) ([]namespace.Namespace, error) {
	names, err := l.Store.ListNamespaces(ctx)
	if err != nil {
		return nil, err
	}

	for i := range names {
		if names[i].Name == l.stale.Namespace {
			names[i].FailoverVersion = l.stale.FailoverVersion
		}
	}

	return names, nil
}

// scopeRecordingRecords records the scopes that PruneExpired gets.
type scopeRecordingRecords struct {
	gate.Records

	calls []namespace.Name
}

// PruneExpired implements gate.Records.
func (r *scopeRecordingRecords) PruneExpired(
	ctx context.Context, ns namespace.Name, req gate.PruneRequest, fence namespace.Fence, e audit.Entry,
) ([]gate.RecordID, error) {
	r.calls = append(r.calls, ns)

	return r.Records.PruneExpired(ctx, ns, req, fence, e)
}

// failingPruneRecords answers every prune with an error.
type failingPruneRecords struct {
	gate.Records

	err error
}

// Query implements gate.Records.
func (r *failingPruneRecords) Query(
	context.Context, namespace.Name, gate.RecordQuery,
) ([]gate.Record, error) {
	return []gate.Record{pruneRecord("gdr-failing", "", "", time.Time{})}, nil
}

// PruneExpired implements gate.Records.
func (r *failingPruneRecords) PruneExpired(
	context.Context, namespace.Name, gate.PruneRequest, namespace.Fence, audit.Entry,
) ([]gate.RecordID, error) {
	return nil, r.err
}

// A short batch still spends one of the run's batches. The next run probes
// the now empty namespaces without spending its budget on them.
func TestRecordPruneSharesBudgetAcrossNamespaces(t *testing.T) {
	t.Parallel()
	st := openRecordPruneStore(t)
	expired := pruneNow().Add(-25 * time.Hour)
	for i := 0; i <= maxPruneBatchesPerRun; i++ {
		ns := createPruneNamespace(t, st, namespace.Name(fmt.Sprintf("team-%03d", i)))
		putPruneRecord(t, st, ns, gate.PointStateWrite, expired)
	}
	settings := &fakeRecordRetention{item: retentionItem("24"), err: nil, calls: 0}
	p := newTestRecordPruner(st.Records(), st, settings, pruneNow, nil)
	first, err := p.run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if first.Batches != maxPruneBatchesPerRun || first.Deleted != maxPruneBatchesPerRun ||
		first.StopReason != recordPruneStopMaxBatches {
		t.Fatalf("first run = %+v, want the shared batch cap", first)
	}
	second, err := p.run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if second.Batches != 1 || second.Deleted != 1 || second.StopReason != recordPruneStopShortBatch {
		t.Fatalf("second run = %+v, want the last record", second)
	}
}

// shortThenFullRecords finishes the first namespace in one batch, then
// keeps the second namespace busy until the run stops.
type shortThenFullRecords struct {
	loopRecords
}

func (r *shortThenFullRecords) PruneExpired(
	ctx context.Context, name namespace.Name, req gate.PruneRequest, fence namespace.Fence, entry audit.Entry,
) ([]gate.RecordID, error) {
	ids, err := r.loopRecords.PruneExpired(ctx, name, req, fence, entry)
	r.batch = gate.MaxPruneBatch
	return ids, err
}

func TestRecordPruneLimitsFullBatchesAfterShortBatch(t *testing.T) {
	t.Parallel()
	st := openRecordPruneStore(t)
	createPruneNamespace(t, st, "acme")
	createPruneNamespace(t, st, "globex")
	records := new(shortThenFullRecords)
	records.batch = 1
	settings := &fakeRecordRetention{item: retentionItem("24"), err: nil, calls: 0}
	res, err := newTestRecordPruner(records, st, settings, pruneNow, nil).run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if records.calls != maxPruneBatchesPerRun || res.Deleted != 1+(maxPruneBatchesPerRun-1)*gate.MaxPruneBatch ||
		res.StopReason != recordPruneStopMaxBatches {
		t.Fatalf(
			"calls = %d, result = %+v, want one short batch and the remaining budget in full batches",
			records.calls,
			res,
		)
	}
}
