package jobstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// The hostile tests of the store layer of a redaction. Each test sends its
// input to jobstore.Store.RedactItem alone, on a transaction in memory that
// rolls back like an adapter does, and then reads every row that the write
// could have changed.

const (
	// hostileMatch stands for the text that a person asks the server to redact
	// from a log. The store must never hold it, copy it or print it.
	hostileMatch = "hunter2-the-match-text"
	// hostileOld and hostileNew are the two versions of the log of the step. The
	// new version is the current version.
	hostileOld = "jlv-old"
	hostileNew = "jlv-new"
	// hostileFence is the failover version of the namespace in the tests.
	hostileFence = 5
)

// errHostileAudit is the error that the transaction gives when its audit append
// fails.
var errHostileAudit = errors.New("audit chain is down")

// hostileTx is the transaction of the tests: the job rows of fakeTx and the
// rows that a redaction reads and writes.
type hostileTx struct {
	*fakeTx
	keyProvider[secret.ItemKeyTx]

	logs       map[string]jobstore.LogRow
	plans      map[string]jobstore.PlanRow
	keys       map[secret.ItemRef]secret.ItemKey
	redactions map[history.ItemRef]history.Redaction
	entries    []audit.Entry
	// entryErr, when set, fails every append of an audit entry.
	entryErr error
	// acceptRepeat, when set, makes InsertRedaction accept a second record of
	// one item, so that only the check of the store can refuse a repeat.
	acceptRepeat bool
}

// hostileSnapshot is the state of a hostileTx at the start of a write.
type hostileSnapshot struct {
	rows       map[job.ID]jobstore.Row
	logs       map[string]jobstore.LogRow
	plans      map[string]jobstore.PlanRow
	keys       map[secret.ItemRef]secret.ItemKey
	redactions map[history.ItemRef]history.Redaction
	entries    []audit.Entry
}

// snapshotOf returns a copy of the state of h.
func snapshotOf(h *hostileTx) hostileSnapshot {
	return hostileSnapshot{
		rows: maps.Clone(h.rows), logs: maps.Clone(h.logs), plans: maps.Clone(h.plans), keys: maps.Clone(h.keys),
		redactions: maps.Clone(h.redactions), entries: slices.Clone(h.entries),
	}
}

// restoreSnapshot sets the state of h to s, as a rollback does.
func restoreSnapshot(h *hostileTx, s hostileSnapshot) {
	h.rows, h.logs, h.plans, h.keys, h.redactions, h.entries = s.rows, s.logs, s.plans, s.keys, s.redactions, s.entries
}

// Plan implements jobstore.Tx.
func (h *hostileTx) Plan(_ context.Context, _ namespace.Name, id string) (jobstore.PlanRow, bool, error) {
	row, ok := h.plans[id]

	return row, ok, nil
}

// UpdatePlan implements jobstore.Tx.
func (h *hostileTx) UpdatePlan(_ context.Context, _ namespace.Name, r jobstore.PlanRow) error {
	if _, ok := h.plans[r.ID]; !ok {
		return job.ErrNotFound
	}

	h.plans[r.ID] = r

	return nil
}

// SetLogExpiry implements jobstore.Tx.
func (h *hostileTx) SetLogExpiry(_ context.Context, _ namespace.Name, id string, expiresMs int64) error {
	row, ok := h.logs[id]
	if !ok {
		return job.ErrNotFound
	}

	row.ExpiresMs = expiresMs
	h.logs[id] = row

	return nil
}

// Log implements jobstore.Tx.
func (h *hostileTx) Log(_ context.Context, _ namespace.Name, id string) (jobstore.LogRow, bool, error) {
	row, ok := h.logs[id]

	return row, ok, nil
}

// RedactionOfItem implements jobstore.Tx.
func (h *hostileTx) RedactionOfItem(_ context.Context, item history.ItemRef) (history.Redaction, bool, error) {
	r, ok := h.redactions[item]

	return r, ok, nil
}

// InsertRedaction implements jobstore.Tx.
func (h *hostileTx) InsertRedaction(_ context.Context, r history.Redaction) error {
	if _, ok := h.redactions[r.Item]; ok && !h.acceptRepeat {
		return history.ErrRedacted
	}

	h.redactions[r.Item] = r

	return nil
}

// ShredItemKey implements jobstore.Tx.
func (h *hostileTx) ShredItemKey(_ context.Context, ref secret.ItemRef, at time.Time) error {
	k, ok := h.keys[ref]
	if !ok {
		return secret.ErrKeyNotFound
	}

	if !k.Shredded() {
		k.ShreddedAt = at
		h.keys[ref] = k
	}

	return nil
}

// AppendAuditEntry implements jobstore.Tx.
func (h *hostileTx) AppendAuditEntry(_ context.Context, e audit.Entry) (audit.Entry, error) {
	if h.entryErr != nil {
		return audit.Entry{}, h.entryErr
	}

	e.Hash = fmt.Sprintf("hash-%d", len(h.entries)+1)
	h.entries = append(h.entries, e)

	return e, nil
}

// keyProvider implements the ItemKeys method of jobstore.Tx. It is generic so
// that its result type is the interface of the port without a lint marker.
type keyProvider[K any] struct {
	keys K
}

// ItemKeys implements jobstore.Tx.
func (p keyProvider[K]) ItemKeys(namespace.Fence) K { return p.keys }

// hostileKeys is the item key part of a hostileTx.
type hostileKeys struct {
	h *hostileTx
}

// CreateItemKey implements secret.ItemKeyTx.
func (v hostileKeys) CreateItemKey(_ context.Context, k secret.ItemKey) (secret.ItemKey, error) {
	v.h.keys[k.Ref] = k

	return k, nil
}

// GetItemKey implements secret.ItemKeyTx.
func (v hostileKeys) GetItemKey(_ context.Context, ref secret.ItemRef) (secret.ItemKey, error) {
	k, ok := v.h.keys[ref]

	switch {
	case !ok:
		return secret.ItemKey{}, secret.ErrKeyNotFound
	case k.Shredded():
		return k, secret.ErrShredded
	default:
		return k, nil
	}
}

// GetNamespace implements secret.ItemKeyTx.
func (v hostileKeys) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{}, namespace.ErrNotFound
}

// hostileRunner runs a write on one hostileTx. Like the runner of an adapter, it
// refuses a fence with a failover version that is not current before it runs
// the write, and it rolls the transaction back when the write fails.
type hostileRunner struct {
	tx *hostileTx
}

// Write implements jobstore.Runner.
func (r hostileRunner) Write(_ context.Context, fence namespace.Fence, fn func(jobstore.Tx) error) error {
	if fence.FailoverVersion != hostileFence {
		return fmt.Errorf("check fence: %w", namespace.ErrFenced)
	}

	snap := snapshotOf(r.tx)

	if err := fn(r.tx); err != nil {
		restoreSnapshot(r.tx, snap)

		return err
	}

	return nil
}

// Read implements jobstore.Runner.
func (r hostileRunner) Read(_ context.Context, fn func(jobstore.Tx) error) error { return fn(r.tx) }

// Logger implements jobstore.Runner.
func (hostileRunner) Logger() *slog.Logger { return nil }

// hostileUnit returns the history unit of the jobs of the tests.
func hostileUnit() history.Unit {
	return history.Unit{Namespace: testNamespace, Tool: "opentofu", ID: testUnitID}
}

// hostileStore is a store over a transaction that holds one job with one step
// and two log versions.
type hostileStore struct {
	s  *jobstore.Store
	tx *hostileTx
}

// newHostileStore returns the store of a job whose step holds the closed log
// version hostileOld, replaced by the current version hostileNew. Every free text
// field of the two versions holds hostileMatch, so that an error that copies a
// field of a version shows it.
func newHostileStore(t *testing.T) *hostileStore {
	t.Helper()

	clock := time.UnixMilli(testClockMs).UTC()
	tx := &hostileTx{
		fakeTx: newFakeTx(clock), keyProvider: keyProvider[secret.ItemKeyTx]{keys: nil},
		logs: map[string]jobstore.LogRow{}, plans: map[string]jobstore.PlanRow{},
		keys:       map[secret.ItemRef]secret.ItemKey{},
		redactions: map[history.ItemRef]history.Redaction{}, entries: nil, entryErr: nil,
		acceptRepeat: false,
	}
	tx.keyProvider.keys = hostileKeys{h: tx}

	old := hostileVersion(hostileOld, "")
	cur := hostileVersion(hostileNew, hostileOld)

	var step job.StepRecord
	step.Name = "plan"
	step.Token = 1
	step.StartedAt = clock
	step.FinishedAt = clock
	step.Log = &cur
	step.Earlier = []job.LogRef{old}

	j := testJob(testUnit(t), clock)
	j.Phases[0].Steps = []job.StepRecord{step}
	tx.put(t, &j)

	for _, v := range []*job.LogRef{&old, &cur} {
		ref, err := job.LogItem(hostileUnit(), v.ID).KeyRef()
		if err != nil {
			t.Fatalf("key ref of %s: %v", v.ID, err)
		}

		tx.keys[ref] = secret.ItemKey{
			CreatedAt: clock, ShreddedAt: time.Time{}, Ref: ref, ID: v.ItemKey, WrapperID: "builtin-1",
			Blob: secret.ItemKeyBlobInfo{MD5: [16]byte{1}, Size: 1, Version: 1, Attempt: "abcdefghij0123456789"},
		}
		tx.logs[v.ID] = jobstore.LogRow{
			ID:        v.ID,
			Job:       j.ID,
			Phase:     0,
			Step:      step.Name,
			Token:     1,
			CreatedMs: 0,
			ExpiresMs: 0,
		}
	}

	return &hostileStore{s: jobstore.New(hostileRunner{tx: tx}, idempotency.JobStartRetention()), tx: tx}
}

// hostileVersion returns a closed log version whose free text fields hold
// hostileMatch.
func hostileVersion(id, replaces string) job.LogRef {
	at := time.UnixMilli(testClockMs).UTC().Add(-time.Hour)

	return job.LogRef{
		ID: id, ItemKey: secret.NewItemKeyID(), Version: 1, Chunks: 1, SHA256: hostileMatch, Size: 1, CreatedAt: at,
		ClosedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
		ReplacedBy: "", Matches: 0, Replaces: replaces,
	}
}

// fence returns the fence of the namespace with its current failover version.
func (h *hostileStore) fence() namespace.Fence {
	return namespace.Fence{Namespace: testNamespace, FailoverVersion: hostileFence}
}

// record returns a valid redaction of the version id, which names its item key.
func (h *hostileStore) record(t *testing.T, id string) history.Redaction {
	t.Helper()

	item := job.LogItem(hostileUnit(), id)

	ref, err := item.KeyRef()
	if err != nil {
		t.Fatalf("key ref of %s: %v", id, err)
	}

	return history.Redaction{
		At: time.UnixMilli(testClockMs).UTC(), Item: item, ID: history.NewRedactionID(),
		By: history.Actor{Subject: "ana", TokenID: "tok-1", JobID: ""}, Reason: "a token in the log",
		Cause: history.CauseRequest, ItemKey: h.tx.keys[ref].ID, AuditHash: "", Blobs: nil, Targets: nil,
	}
}

// entry returns the audit entry of a redaction of the version id.
func (h *hostileStore) entry(id string) audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: testNamespace, Subject: "ana", IDPSubject: "", TokenID: "tok-1",
		Action: "unit:redact", Object: "opentofu:acme/" + testUnitID, Version: id, ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "192.0.2.1", UserAgent: "hostile", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "req-1", ObjectID: testUnitID, PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}
}

// checkUnchanged fails unless the rows are as newHostileStore made them: no key
// is shredded, no version is redacted, and the job, the redactions and the audit
// log did not change.
func (h *hostileStore) checkUnchanged(t *testing.T, before hostileSnapshot) {
	t.Helper()

	for ref := range h.tx.keys {
		if k := h.tx.keys[ref]; k.Shredded() {
			t.Errorf("item key of %s is shredded, want it kept", ref.Item)
		}
	}

	if !maps.EqualFunc(h.tx.rows, before.rows, func(a, b jobstore.Row) bool { return a == b }) {
		t.Error("a job row changed, want the rows as they were")
	}

	if !maps.Equal(h.tx.plans, before.plans) {
		t.Error("a plan row changed, want the rows as they were")
	}

	if len(h.tx.redactions) != 0 {
		t.Errorf("redactions = %d, want none", len(h.tx.redactions))
	}

	if len(h.tx.entries) != 0 {
		t.Errorf("audit entries = %d, want none", len(h.tx.entries))
	}
}

// TestHostileRedactItemControl is the control of the other tests: with a valid
// fence and a working audit chain, the old version is redacted, so the checks
// of "nothing changed" are not true by accident.
func TestHostileRedactItemControl(t *testing.T) {
	t.Parallel()

	h := newHostileStore(t)

	if _, err := h.s.RedactItem(t.Context(), h.record(t, hostileOld), nil, h.entry(hostileOld), h.fence()); err != nil {
		t.Fatalf("RedactItem of the old version = %v", err)
	}

	shredded := 0

	for ref := range h.tx.keys {
		if k := h.tx.keys[ref]; k.Shredded() {
			shredded++
		}
	}

	if shredded != 1 || len(h.tx.redactions) != 1 || len(h.tx.entries) != 1 {
		t.Errorf("shredded keys = %d, redactions = %d, entries = %d, want 1 of each", shredded,
			len(h.tx.redactions), len(h.tx.entries))
	}
}

// TestHostileRedactItemAuditInsertFails proves that a failed audit append in the
// middle of RedactItem leaves no row changed: the job row and the key are
// written before the audit append, and the error rolls them back.
func TestHostileRedactItemAuditInsertFails(t *testing.T) {
	t.Parallel()

	h := newHostileStore(t)
	before := snapshotOf(h.tx)
	h.tx.entryErr = errHostileAudit

	_, err := h.s.RedactItem(t.Context(), h.record(t, hostileOld), nil, h.entry(hostileOld), h.fence())
	if !errors.Is(err, errHostileAudit) {
		t.Fatalf("RedactItem with a failed audit append = %v, want %v", err, errHostileAudit)
	}

	h.checkUnchanged(t, before)
}

// TestHostileRedactItemOldHolderFence proves that the fence of an old holder
// answers namespace.ErrFenced and writes nothing.
func TestHostileRedactItemOldHolderFence(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fence namespace.Fence
		name  string
	}{
		{name: "an old failover version", fence: namespace.Fence{Namespace: testNamespace, FailoverVersion: hostileFence - 1}},
		{name: "a newer failover version", fence: namespace.Fence{Namespace: testNamespace, FailoverVersion: hostileFence + 1}},
		{name: "another namespace", fence: namespace.Fence{Namespace: "other", FailoverVersion: hostileFence}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHostileStore(t)
			before := snapshotOf(h.tx)

			_, err := h.s.RedactItem(t.Context(), h.record(t, hostileOld), nil, h.entry(hostileOld), tc.fence)
			if !errors.Is(err, namespace.ErrFenced) {
				t.Fatalf("RedactItem with the fence of %s = %v, want ErrFenced", tc.name, err)
			}

			h.checkUnchanged(t, before)
		})
	}
}

// TestHostileRedactItemCurrentVersion proves that the current version of a log
// is refused with history.ErrLatest for a request, and nothing is written.
func TestHostileRedactItemCurrentVersion(t *testing.T) {
	t.Parallel()

	h := newHostileStore(t)
	before := snapshotOf(h.tx)

	_, err := h.s.RedactItem(t.Context(), h.record(t, hostileNew), nil, h.entry(hostileNew), h.fence())
	if !errors.Is(err, history.ErrLatest) {
		t.Fatalf("RedactItem of the current version = %v, want history.ErrLatest", err)
	}

	h.checkUnchanged(t, before)
}

// TestHostileRedactItemOfAnotherKind proves that the store refuses an item that
// is no plan and no log version with history.ErrInvalidRedaction, and writes
// nothing.
func TestHostileRedactItemOfAnotherKind(t *testing.T) {
	t.Parallel()

	h := newHostileStore(t)
	before := snapshotOf(h.tx)

	r := h.record(t, hostileOld)
	r.Item = history.ItemRef{Unit: hostileUnit(), Kind: secret.ItemKindState, Item: hostileOld}

	_, err := h.s.RedactItem(t.Context(), r, nil, h.entry(hostileOld), h.fence())
	if !errors.Is(err, history.ErrInvalidRedaction) {
		t.Fatalf("RedactItem of a state item = %v, want history.ErrInvalidRedaction", err)
	}

	h.checkUnchanged(t, before)
}

// TestHostileRedactItemInvalidAuditEntry proves that the store refuses an audit
// entry that is not valid with audit.ErrInvalidEntry, writes nothing, and holds
// no match text in the error.
func TestHostileRedactItemInvalidAuditEntry(t *testing.T) {
	t.Parallel()

	h := newHostileStore(t)
	before := snapshotOf(h.tx)

	e := h.entry(hostileOld)
	e.Action = ""

	_, err := h.s.RedactItem(t.Context(), h.record(t, hostileOld), nil, e, h.fence())
	if err == nil {
		t.Fatal("RedactItem with an invalid audit entry = nil, want audit.ErrInvalidEntry")
	}

	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("RedactItem with an invalid audit entry = %v, want audit.ErrInvalidEntry", err)
	}

	if strings.Contains(err.Error(), hostileMatch) {
		t.Errorf("error %q holds the match text", err)
	}

	h.checkUnchanged(t, before)
}

// TestHostileRedactItemAuditEntryOfAnotherNamespace proves that the store refuses
// an audit entry that names another namespace than the fence with
// audit.ErrInvalidEntry, and writes no record, no key change and no audit entry.
// The entry is valid in every other field, so only the namespace check can
// refuse it.
func TestHostileRedactItemAuditEntryOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	h := newHostileStore(t)
	before := snapshotOf(h.tx)

	e := h.entry(hostileOld)
	e.Namespace = "other"

	_, err := h.s.RedactItem(t.Context(), h.record(t, hostileOld), nil, e, h.fence())
	if err == nil {
		t.Fatal("RedactItem with an audit entry of another namespace = nil, want audit.ErrInvalidEntry")
	}

	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("RedactItem with an audit entry of another namespace = %v, want audit.ErrInvalidEntry", err)
	}

	h.checkUnchanged(t, before)
}

// TestHostileRedactItemRepeatAnswersRedacted proves that the store itself refuses
// a second redaction of one item with history.ErrRedacted and the stored
// record, and writes nothing. The transaction accepts a repeat here, so no
// other layer can refuse it.
func TestHostileRedactItemRepeatAnswersRedacted(t *testing.T) {
	t.Parallel()

	h := newHostileStore(t)
	h.tx.acceptRepeat = true

	first, err := h.s.RedactItem(t.Context(), h.record(t, hostileOld), nil, h.entry(hostileOld), h.fence())
	if err != nil {
		t.Fatalf("first RedactItem = %v", err)
	}

	before := snapshotOf(h.tx)

	got, err := h.s.RedactItem(t.Context(), h.record(t, hostileOld), nil, h.entry(hostileOld), h.fence())
	if !errors.Is(err, history.ErrRedacted) {
		t.Fatalf("second RedactItem = %v, want history.ErrRedacted", err)
	}

	if got.ID != first.ID {
		t.Errorf("record of the second call = %q, want the stored record %q", got.ID, first.ID)
	}

	if len(h.tx.redactions) != len(before.redactions) || len(h.tx.entries) != len(before.entries) {
		t.Errorf("redactions = %d, entries = %d, want %d and %d", len(h.tx.redactions), len(h.tx.entries),
			len(before.redactions), len(before.entries))
	}

	if h.tx.redactions[first.Item].ID != first.ID {
		t.Error("the stored record changed, want the first record")
	}
}

// TestHostileRedactItemKeyMismatch proves that a record and a key record that
// do not name the item key of the version are refused with
// history.ErrInvalidRedaction, and that nothing is written. Each row breaks one
// of the two comparisons alone.
func TestHostileRedactItemKeyMismatch(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		mutate func(t *testing.T, h *hostileStore, r *history.Redaction)
		name   string
	}{
		{name: "the record names another key", mutate: func(_ *testing.T, _ *hostileStore, r *history.Redaction) {
			r.ItemKey = secret.NewItemKeyID()
		}},
		{name: "the key record has another ID", mutate: func(t *testing.T, h *hostileStore, _ *history.Redaction) {
			t.Helper()

			h.setKeyID(t, hostileOld, secret.NewItemKeyID())
		}},
		{name: "the version names another key", mutate: func(t *testing.T, h *hostileStore, r *history.Redaction) {
			t.Helper()

			r.ItemKey = secret.NewItemKeyID()
			h.setKeyID(t, hostileOld, r.ItemKey)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHostileStore(t)
			r := h.record(t, hostileOld)
			tc.mutate(t, h, &r)

			before := snapshotOf(h.tx)

			_, err := h.s.RedactItem(t.Context(), r, nil, h.entry(hostileOld), h.fence())
			if !errors.Is(err, history.ErrInvalidRedaction) {
				t.Fatalf("RedactItem with %s = %v, want history.ErrInvalidRedaction", tc.name, err)
			}

			h.checkUnchanged(t, before)
		})
	}
}

// setKeyID sets the ID of the stored item key record of the log version id.
func (h *hostileStore) setKeyID(t *testing.T, id string, keyID secret.ItemKeyID) {
	t.Helper()

	ref, err := job.LogItem(hostileUnit(), id).KeyRef()
	if err != nil {
		t.Fatalf("key ref of %s: %v", id, err)
	}

	k := h.tx.keys[ref]
	k.ID = keyID
	h.tx.keys[ref] = k
}

// TestHostileRedactItemLogOfAnotherUnit proves that a log version is never
// redacted under the name of another unit of the same namespace: the answer is
// history.ErrItemNotFound, and nothing is written.
func TestHostileRedactItemLogOfAnotherUnit(t *testing.T) {
	t.Parallel()

	h := newHostileStore(t)
	before := snapshotOf(h.tx)

	r := h.record(t, hostileOld)
	r.Item = job.LogItem(history.Unit{Namespace: testNamespace, Tool: "opentofu", ID: "unt-other"}, hostileOld)

	_, err := h.s.RedactItem(t.Context(), r, nil, h.entry(hostileOld), h.fence())
	if !errors.Is(err, history.ErrItemNotFound) {
		t.Fatalf("RedactItem of a log version under another unit = %v, want history.ErrItemNotFound", err)
	}

	h.checkUnchanged(t, before)
}

// TestHostileRedactItemHoldsNoMatchText proves that no audit field, no record
// and no error text holds the text that a person asks to redact. Each version
// of the job holds the text in its free fields, so a store that copies a field
// of a version into an error or an entry shows it.
func TestHostileRedactItemHoldsNoMatchText(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		prepare func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry)
		name    string
	}{
		{name: "a redaction", prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			return h.record(t, hostileOld), h.entry(hostileOld)
		}},
		{name: "the current version", prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			return h.record(t, hostileNew), h.entry(hostileNew)
		}},
		{name: "a record of another item key", prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			r := h.record(t, hostileOld)
			r.ItemKey = secret.NewItemKeyID()

			return r, h.entry(hostileOld)
		}},
		{name: "an unknown version", prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			r := h.record(t, hostileOld)
			r.Item = job.LogItem(hostileUnit(), "jlv-unknown")

			return r, h.entry("jlv-unknown")
		}},
		{name: "an invalid audit entry", prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			e := h.entry(hostileOld)
			e.Action = ""

			return h.record(t, hostileOld), e
		}},
		{name: "a failed audit append", prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			h.tx.entryErr = errHostileAudit

			return h.record(t, hostileOld), h.entry(hostileOld)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHostileStore(t)
			r, e := tc.prepare(t, h)

			stored, err := h.s.RedactItem(t.Context(), r, []string{"dir:/backups"}, e, h.fence())

			// The second call finds the version redacted: its error and its stored
			// record are read too.
			again, againErr := h.s.RedactItem(t.Context(), r, nil, e, h.fence())

			texts := h.storedTexts()
			texts = append(texts, fmt.Sprint(err), fmt.Sprint(againErr), recordText(&stored), recordText(&again))

			for _, text := range texts {
				if strings.Contains(text, hostileMatch) {
					t.Errorf("%s: %q holds the match text", tc.name, text)
				}
			}
		})
	}
}

// recordText returns every field of the record r, with its name, as text.
func recordText(r *history.Redaction) string {
	return fmt.Sprintf("%+v", *r)
}

// storedTexts returns every field of each stored redaction record and of each
// stored audit entry, with its name, as text.
func (h *hostileStore) storedTexts() []string {
	texts := make([]string, 0, len(h.tx.redactions)+len(h.tx.entries))

	for item := range h.tx.redactions {
		rec := h.tx.redactions[item]
		texts = append(texts, recordText(&rec))
	}

	for i := range h.tx.entries {
		texts = append(texts, fmt.Sprintf("%+v", h.tx.entries[i]))
	}

	return texts
}

// hostilePlan is the ID of the plan of the plan tests. The free text fields of
// the plan hold hostileMatch.
const hostilePlan = "pln-hostile"

// hostilePlanParts returns the parts of a plan row whose free text fields hold
// hostileMatch.
func hostilePlanParts() string {
	return fmt.Sprintf(`[{"kind":"plan-display","size":1,"sha256":%q,"secret":false,"storedSize":1,`+
		`"storedMd5":%q}]`, hostileMatch, hostileMatch)
}

// hostilePlanBody returns the body of the plan row of the plan id. The body
// names the item key with the ID key and holds the JSON text parts. A body whose
// parts are "[]" is the body of a reserve.
func hostilePlanBody(id string, key secret.ItemKeyID, parts string) string {
	return fmt.Sprintf(`{"id":%q,"itemKey":%q,"stateVersion":%q,"parts":%s,"createdAt":"2026-01-01T00:00:00Z",`+
		`"expiresAt":"2027-01-01T00:00:00Z","redactedAt":"0001-01-01T00:00:00Z","reservePhase":0,`+
		`"reserveOperation":"","reserveToken":0}`, id, key, hostileMatch, parts)
}

// newHostilePlanStore returns the store of newHostileStore with one plan: the
// plan phase of the job holds it, the plan row stores it, and its item key
// record is not shredded. The job is in the state state.
func newHostilePlanStore(t *testing.T, state job.State) *hostileStore {
	t.Helper()

	h := newHostileStore(t)

	row := h.tx.rows["job-1"]

	j, err := jobstore.RowToJob(&row)
	if err != nil {
		t.Fatalf("decode the job: %v", err)
	}

	at := time.UnixMilli(testClockMs).UTC().Add(-time.Hour)
	plan := job.PlanRef{
		ID: hostilePlan, ItemKey: secret.NewItemKeyID(), StateVersion: hostileMatch,
		Parts: []job.PlanPart{{
			Kind: job.OutputPlanDisplay, Size: 1, SHA256: hostileMatch, Secret: false, StoredSize: 1,
			StoredMD5: hostileMatch,
		}},
		CreatedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
	}

	j.Phases[0].Plan = &plan
	j.State = state

	h.tx.put(t, &j)

	ref, err := job.PlanItem(hostileUnit(), hostilePlan).KeyRef()
	if err != nil {
		t.Fatalf("key ref of %s: %v", hostilePlan, err)
	}

	h.tx.keys[ref] = secret.ItemKey{
		CreatedAt: at, ShreddedAt: time.Time{}, Ref: ref, ID: plan.ItemKey, WrapperID: "builtin-1",
		Blob: secret.ItemKeyBlobInfo{MD5: [16]byte{1}, Size: 1, Version: 1, Attempt: "abcdefghij0123456789"},
	}
	h.tx.plans[hostilePlan] = jobstore.PlanRow{
		ID: hostilePlan, Job: j.ID, Body: hostilePlanBody(hostilePlan, plan.ItemKey, hostilePlanParts()),
		CreatedMs: at.UnixMilli(), ExpiresMs: 0,
	}

	return h
}

// planRecord returns a valid redaction of the plan, which names its item key.
func (h *hostileStore) planRecord(t *testing.T) history.Redaction {
	t.Helper()

	item := job.PlanItem(hostileUnit(), hostilePlan)

	ref, err := item.KeyRef()
	if err != nil {
		t.Fatalf("key ref of %s: %v", hostilePlan, err)
	}

	return history.Redaction{
		At: time.UnixMilli(testClockMs).UTC(), Item: item, ID: history.NewRedactionID(),
		By: history.Actor{Subject: "ana", TokenID: "tok-1", JobID: ""}, Reason: "a secret in the plan",
		Cause: history.CauseRequest, ItemKey: h.tx.keys[ref].ID, AuditHash: "", Blobs: nil, Targets: nil,
	}
}

// planRowMark returns the redaction time of the plan in the plan row.
func (h *hostileStore) planRowMark(t *testing.T) time.Time {
	t.Helper()

	var body struct {
		RedactedAt time.Time `json:"redactedAt"`
	}

	if err := json.Unmarshal([]byte(h.tx.plans[hostilePlan].Body), &body); err != nil {
		t.Fatalf("decode the plan row: %v", err)
	}

	return body.RedactedAt
}

// planJobMark returns the redaction time of the plan in the plan of the job.
func (h *hostileStore) planJobMark(t *testing.T) time.Time {
	t.Helper()

	row := h.tx.rows["job-1"]

	j, err := jobstore.RowToJob(&row)
	if err != nil {
		t.Fatalf("decode the job: %v", err)
	}

	return j.Phases[0].Plan.RedactedAt
}

// TestHostileRedactPlanControl is the control of the plan tests: with a valid
// fence, a working audit chain and a job that has ended, the plan is redacted,
// and both of its marks are set, so the checks of "nothing changed" are not
// true by accident.
func TestHostileRedactPlanControl(t *testing.T) {
	t.Parallel()

	h := newHostilePlanStore(t, job.StateSucceeded)
	r := h.planRecord(t)

	if _, err := h.s.RedactItem(t.Context(), r, nil, h.entry(hostilePlan), h.fence()); err != nil {
		t.Fatalf("RedactItem of the plan = %v", err)
	}

	rowAt, jobAt := h.planRowMark(t), h.planJobMark(t)
	if !rowAt.Equal(r.At) || !jobAt.Equal(r.At) {
		t.Errorf("marks of the plan row and the plan of the job = %v, %v, want %v", rowAt, jobAt, r.At)
	}

	shredded := 0

	for ref := range h.tx.keys {
		if k := h.tx.keys[ref]; k.Shredded() {
			shredded++
		}
	}

	if shredded != 1 || len(h.tx.redactions) != 1 || len(h.tx.entries) != 1 {
		t.Errorf("shredded keys = %d, redactions = %d, entries = %d, want 1 of each", shredded,
			len(h.tx.redactions), len(h.tx.entries))
	}
}

// TestHostileRedactPlanAuditInsertFails proves that a failed audit append in the
// middle of RedactItem leaves no row changed: the plan row, the job row and the
// key are written before the audit append, and the error rolls them back.
func TestHostileRedactPlanAuditInsertFails(t *testing.T) {
	t.Parallel()

	h := newHostilePlanStore(t, job.StateSucceeded)
	before := snapshotOf(h.tx)
	h.tx.entryErr = errHostileAudit

	_, err := h.s.RedactItem(t.Context(), h.planRecord(t), nil, h.entry(hostilePlan), h.fence())
	if !errors.Is(err, errHostileAudit) {
		t.Fatalf("RedactItem of a plan with a failed audit append = %v, want %v", err, errHostileAudit)
	}

	h.checkUnchanged(t, before)
}

// TestHostileRedactPlanOldHolderFence proves that the fence of an old holder
// answers namespace.ErrFenced and writes nothing, for a plan.
func TestHostileRedactPlanOldHolderFence(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fence namespace.Fence
		name  string
	}{
		{name: "an old failover version", fence: namespace.Fence{Namespace: testNamespace, FailoverVersion: hostileFence - 1}},
		{name: "a newer failover version", fence: namespace.Fence{Namespace: testNamespace, FailoverVersion: hostileFence + 1}},
		{name: "another namespace", fence: namespace.Fence{Namespace: "other", FailoverVersion: hostileFence}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHostilePlanStore(t, job.StateSucceeded)
			before := snapshotOf(h.tx)

			_, err := h.s.RedactItem(t.Context(), h.planRecord(t), nil, h.entry(hostilePlan), tc.fence)
			if !errors.Is(err, namespace.ErrFenced) {
				t.Fatalf("RedactItem of a plan with the fence of %s = %v, want ErrFenced", tc.name, err)
			}

			h.checkUnchanged(t, before)
		})
	}
}

// TestHostileRedactPlanJobNotEnded proves that the plan of a job that has not
// ended is refused with history.ErrInProgress, and nothing is written.
func TestHostileRedactPlanJobNotEnded(t *testing.T) {
	t.Parallel()

	h := newHostilePlanStore(t, job.StateRunning)
	before := snapshotOf(h.tx)

	_, err := h.s.RedactItem(t.Context(), h.planRecord(t), nil, h.entry(hostilePlan), h.fence())
	if !errors.Is(err, history.ErrInProgress) {
		t.Fatalf("RedactItem of the plan of a job that has not ended = %v, want history.ErrInProgress", err)
	}

	h.checkUnchanged(t, before)
}

// TestHostileRedactPlanOfAnotherOwner proves that a plan is never redacted under
// the name of a unit or a namespace that does not own it: the answer is
// history.ErrItemNotFound, and nothing is written.
func TestHostileRedactPlanOfAnotherOwner(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		unit history.Unit
	}{
		{name: "another unit of the namespace", unit: history.Unit{Namespace: testNamespace, Tool: "opentofu", ID: "unt-other"}},
		{name: "another tool", unit: history.Unit{Namespace: testNamespace, Tool: "pulumi", ID: testUnitID}},
		{name: "another namespace", unit: history.Unit{Namespace: "other", Tool: "opentofu", ID: testUnitID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHostilePlanStore(t, job.StateSucceeded)
			before := snapshotOf(h.tx)

			r := h.planRecord(t)
			r.Item = job.PlanItem(tc.unit, hostilePlan)

			e := h.entry(hostilePlan)
			e.Namespace = tc.unit.Namespace

			fence := namespace.Fence{Namespace: tc.unit.Namespace, FailoverVersion: hostileFence}

			_, err := h.s.RedactItem(t.Context(), r, nil, e, fence)
			if !errors.Is(err, history.ErrItemNotFound) {
				t.Fatalf("RedactItem of a plan under %s = %v, want history.ErrItemNotFound", tc.name, err)
			}

			h.checkUnchanged(t, before)
		})
	}
}

// TestHostileRedactPlanReserve proves that the row of a reserve, which has no
// part, is not a plan: the answer is history.ErrItemNotFound, and nothing is
// written.
func TestHostileRedactPlanReserve(t *testing.T) {
	t.Parallel()

	h := newHostilePlanStore(t, job.StateSucceeded)

	row := h.tx.plans[hostilePlan]
	row.Body = hostilePlanBody(hostilePlan, h.planRecord(t).ItemKey, "[]")
	h.tx.plans[hostilePlan] = row

	before := snapshotOf(h.tx)

	_, err := h.s.RedactItem(t.Context(), h.planRecord(t), nil, h.entry(hostilePlan), h.fence())
	if !errors.Is(err, history.ErrItemNotFound) {
		t.Fatalf("RedactItem of a reserved plan = %v, want history.ErrItemNotFound", err)
	}

	h.checkUnchanged(t, before)
}

// TestHostileRedactPlanHoldsNoMatchText proves that no audit field, no record
// and no error text holds the text that a plan holds in its free fields.
func TestHostileRedactPlanHoldsNoMatchText(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		prepare func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry)
		name    string
		state   job.State
	}{
		{name: "a redaction", state: job.StateSucceeded, prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			return h.planRecord(t), h.entry(hostilePlan)
		}},
		{name: "a job that has not ended", state: job.StateRunning, prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			return h.planRecord(t), h.entry(hostilePlan)
		}},
		{name: "a plan of another unit", state: job.StateSucceeded, prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			r := h.planRecord(t)
			r.Item = job.PlanItem(history.Unit{Namespace: testNamespace, Tool: "opentofu", ID: "unt-other"}, hostilePlan)

			return r, h.entry(hostilePlan)
		}},
		{name: "a record of another item key", state: job.StateSucceeded, prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			r := h.planRecord(t)
			r.ItemKey = secret.NewItemKeyID()

			return r, h.entry(hostilePlan)
		}},
		{name: "an invalid audit entry", state: job.StateSucceeded, prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			e := h.entry(hostilePlan)
			e.Action = ""

			return h.planRecord(t), e
		}},
		{name: "a failed audit append", state: job.StateSucceeded, prepare: func(t *testing.T, h *hostileStore) (history.Redaction, audit.Entry) {
			t.Helper()

			h.tx.entryErr = errHostileAudit

			return h.planRecord(t), h.entry(hostilePlan)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHostilePlanStore(t, tc.state)
			r, e := tc.prepare(t, h)

			stored, err := h.s.RedactItem(t.Context(), r, []string{"dir:/backups"}, e, h.fence())

			// The second call finds the plan redacted: its error and its stored
			// record are read too.
			again, againErr := h.s.RedactItem(t.Context(), r, nil, e, h.fence())

			texts := h.storedTexts()
			texts = append(texts, fmt.Sprint(err), fmt.Sprint(againErr), recordText(&stored), recordText(&again))

			for _, text := range texts {
				if strings.Contains(text, hostileMatch) {
					t.Errorf("%s: %q holds the match text", tc.name, text)
				}
			}
		})
	}
}
