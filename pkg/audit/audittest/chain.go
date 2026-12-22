package audittest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ChainStore is every port the chain cases exercise: the audit store, the
// server scope, the chain state and the check of many scopes.
type ChainStore interface {
	Store
	audit.ServerStore
	audit.MultiAppender
	audit.ChainStore
	audit.ScopesChecker
}

// ChainApprover is the test-only approval port the approval cases use: it
// appends an approval entry and starts its migration operation in one
// transaction.
type ChainApprover interface {
	// ApproveChainChange appends e and starts fixed, or the operation of
	// retryKey when fixed names an ended operation, in one transaction that
	// also marks the wait as audit.ApproveWait decides. So a withdrawal of the
	// wait and an approval have one winner. It returns
	// audit.ErrNoChainChange when no change waits,
	// audit.ErrChainRecordChanged when the record holds another change than
	// started, audit.ErrChainMigrating while a migration can run, and
	// durable.ErrKeyConflict when the fixed key names an operation of
	// another kind.
	ApproveChainChange(
		ctx context.Context, e audit.Entry, started audit.ChainChange, fixed durable.StartRequest, retryKey string,
	) (durable.Operation, error)
}

// ChainBreaker breaks audit appends for the rollback case.
type ChainBreaker interface {
	// BreakAuditAppends breaks every later audit append. It returns an error
	// when the break hook fails.
	BreakAuditAppends(ctx context.Context) error
}

// ChainOperations answers the durable operations for the approval cases.
type ChainOperations interface {
	// DurableOperationsPort answers the durable operations of the store.
	DurableOperationsPort() durable.Store
}

// ChainTestStore is one fresh, empty store with the tamper hook of
// TestStore, so a case can change an entry behind the back of the store.
// Reopen answers a second handle on the same database. It is nil for an
// adapter that allows one handle per database: the case that needs a fresh
// handle then skips. DeleteChainState deletes the row of the chain state
// behind the back of the store, as a corrupt database lacks it.
// FailLastInsert refuses request "last" after request "first" in the same scope.
type ChainTestStore struct {
	Store            ChainStore
	FailLastInsert   func(t *testing.T)
	TamperEntry      func(t *testing.T, ns namespace.Name, seq int64, field, value string)
	Reopen           func(t *testing.T) ChainStore
	DeleteChainState func(t *testing.T)
}

// ChainFactory returns a fresh, empty store for one chain subtest.
type ChainFactory func(t *testing.T) ChainTestStore

// StoreRecord makes rec the chain record of s, whatever s holds. It is the
// setup of a test: a server decides from the record that it read.
func StoreRecord(ctx context.Context, s audit.ChainStore, rec audit.ChainRecord) error {
	_, err := audit.UpdateChainRecord(ctx, s, func(audit.ChainRecord) (audit.ChainRecord, error) {
		return rec, nil
	})

	return err
}

// ApproveRecord marks the record of s as an approval of change does: a change
// waits, with the time of the approval. It writes no entry and starts no
// operation.
func ApproveRecord(ctx context.Context, s audit.ChainStore, change audit.ChainChange) error {
	_, err := audit.UpdateChainRecord(ctx, s, func(rec audit.ChainRecord) (audit.ChainRecord, error) {
		rec.Pending = true

		return audit.ApproveWait(rec, audit.ChangeOf(rec), change.At)
	})

	return err
}

// Migrate runs the migration of change in s, after an approval of change on
// the record that s holds.
func Migrate(ctx context.Context, s audit.ChainStore, fences []namespace.Fence, change audit.ChainChange) error {
	rec, err := s.ChainRecord(ctx)
	if err != nil {
		return fmt.Errorf("read the chain record: %w", err)
	}

	if err := ApproveRecord(ctx, s, change); err != nil {
		return err
	}

	return audit.MigrateChain(ctx, s, fences, change, audit.ChangeOf(rec))
}

// RunChain executes the conformance cases of audit.ChainStore and of the
// chain check against stores produced by newStore: the chain from the first
// entry, its end, a new start with the digest of the earlier entries, and
// the changes that the check must find.
func RunChain(t *testing.T, newStore ChainFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s ChainTestStore)
		name string
	}{
		{name: "a new store keeps the chain on from the first entry", test: testChainDefaultOn},
		{name: "step changes", test: testChainStepChanges},
		{name: "batch concurrent writes", test: testBatchWrites},
		{name: "batch exhausted sequence", test: testBatchExhausted},
		{name: "batch rollback", test: testBatchRollback},
		{name: "batch invalid entries", test: testBatchInvalid},
		{name: "batch fence", test: testBatchFence},
		{name: "batch missing chain state", test: testBatchMissingState},
		{name: "batch corrupt predecessor", test: testBatchCorrupt},
		{name: "an oversized user agent leaves the chain head unchanged", test: testChainUserAgentLimit},
		{name: "an oversized object leaves the chain head unchanged", test: testChainFieldLimit},
		{name: "a missing chain state row is ErrChainStateMissing", test: testChainStateMissing},
		{name: "an end entry closes the chain and later entries hold no hash", test: testChainEnd},
		{name: "a start entry holds the digest of the earlier entries", test: testChainStartDigest},
		{name: "a changed entry before a start entry is found", test: testChainChangedBeforeStart},
		{
			name: "a changed hashed entry before a start entry fails at its sequence",
			test: testChainChangedHashedBeforeStart,
		},
		{name: "a removed hash inside the chain is found", test: testChainStrippedInside},
		{name: "a renamed end entry is found", test: testChainEndRenamed},
		{name: "a scope that began after the chain went off checks as valid", test: testChainScopeAfterOff},
		{name: "a scope without a chain that began while it was on is found", test: testChainScopeBeforeOff},
		{name: "a chain that ends while the state is on is found", test: testChainEndedWhileOn},
		{name: "a chain that goes on while the state is off is found", test: testChainOpenWhileOff},
		{name: "a row below sequence 1 is found", test: testChainRowBelowOne},
		{name: "the log agrees with the state after each migration", test: testChainLogAgrees},
		{name: "a second migration to the same state writes no entry", test: testChainMigrateTwice},
		{name: "concurrent end entries write one entry", test: testChainConcurrentEnds},
		{name: "each namespace entry holds its failover version under the hash", test: testChainFenceVersion},
		{name: "a stored chain from before the change passes the check", test: testChainCheckPassesOldChain},
		{name: "a chain of entries without a block passes the check", test: testChainCheckPassesEntriesWithoutBlock},
		{name: "a stored row with a partial origin is refused on read", test: testStoreRefusesPartialOriginRow},
		{name: "a changed byte of the agent block is found", test: testAuditTamperedBlockFailsCheck},
		{name: "a stale fence refuses a start entry", test: testChainStaleFence},
		{name: "the chain record round-trips", test: testChainRecordRoundTrip},
		{name: "a swap from a changed chain record changes nothing", test: testChainRecordSwapStale},
		{name: "a swap compares each field of the chain record", test: testChainRecordSwapFields},
		{name: "concurrent swaps of one chain record have one winner", test: testChainRecordSwapRace},
		{name: "concurrent updates of the chain record lose no change", test: testChainRecordUpdates},
		{name: "a withdrawal before an approval wins", test: testChainWithdrawThenApprove},
		{name: "an approval before a withdrawal wins", test: testChainApproveThenWithdraw},
		{name: "a concurrent approval and withdrawal have one winner", test: testChainApproveWithdrawRace},
		{name: "an approval from an old decision starts nothing", test: testChainApproveOldDecision},
		{name: "a migration without the time of its approval changes nothing", test: testChainMigrateWithoutApprovalTime},
		{name: "a stopped worker never replaces a withdrawn change", test: testChainWithdrawnWhileStopped},
		{name: "a stopped worker to off changes nothing after its change ended", test: testChainStoppedWorkerOff},
		{name: "a stopped worker to on changes nothing after its change ended", test: testChainStoppedWorkerOn},
		{name: "a check of each scope answers the result of check", test: testChainCheckEach},
		{name: "concurrent appends keep the chain", test: testChainConcurrentAppends},
		{
			name: "two appends between the end entry and the stored state write no hash",
			test: testChainAppendAfterEndTwo,
		},
		{
			name: "three appends between the end entry and the stored state write no hash",
			test: testChainAppendAfterEndThree,
		},
		{
			name: "an append between the stored state and the start entry holds no hash",
			test: testChainAppendAfterStateBeforeStart,
		},
		{
			name: "an append after a failed migration to on stays unhashed until the start entry",
			test: testChainAppendAfterFailedMigration,
		},
		{name: "a second handle follows the stored state", test: testChainSecondHandle},
		{name: "one approval writes one approval entry and one operation", test: testChainApproveOne},
		{name: "a conflicting start key writes no entry", test: testChainApproveConflictingKey},
		{name: "no pending change answers its sentinel error", test: testChainApproveNoChange},
		{name: "a failed audit append leaves no entry and no operation", test: testChainApproveRollback},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// chainStep is the time between two events of a case.
const chainStep = 10 * time.Second

// timeline writes the events of one case at fixed times, one chainStep
// apart.
type timeline struct {
	at  time.Time
	t   *testing.T
	s   ChainStore
	ns  namespace.Namespace
	req int
}

// newTimeline creates the namespace acme in s and starts the clock.
func newTimeline(t *testing.T, s ChainStore) *timeline {
	t.Helper()

	return &timeline{at: now(), t: t, s: s, ns: newNamespace(t, s), req: 0}
}

// tick advances the clock by one step and answers the new time.
func (tl *timeline) tick() time.Time {
	tl.at = tl.at.Add(chainStep)

	return tl.at
}

// append appends n entries to acme, one step apart.
func (tl *timeline) append(n int) []audit.Entry {
	tl.t.Helper()

	out := make([]audit.Entry, 0, n)

	for range n {
		tl.req++
		e := newEntry(tl.ns.Name, "admin", "req-"+strconv.Itoa(tl.req), tl.tick())
		out = append(out, appendEntry(tl.t, tl.s, tl.ns.Fence(), e))
	}

	return out
}

// migrate runs the migration of a change to state in acme and in the server
// scope, by alice.
func (tl *timeline) migrate(state audit.ChainState) {
	tl.t.Helper()

	fences := []namespace.Fence{tl.ns.Fence(), audit.ServerFence()}
	change := audit.ChainChange{At: tl.tick(), By: "alice", To: state}

	if err := Migrate(tl.t.Context(), tl.s, fences, change); err != nil {
		tl.t.Fatalf("migrate the chain %s: %v", state, err)
	}
}

// strip removes the hash and the previous hash of the entries of ns at the
// sequences seqs.
func strip(t *testing.T, ts ChainTestStore, ns namespace.Name, seqs ...int64) {
	t.Helper()

	for _, seq := range seqs {
		ts.TamperEntry(t, ns, seq, "hash", "")
		ts.TamperEntry(t, ns, seq, "prev_hash", "")
	}
}

// check runs Check on ns and fails the test on error.
func check(t *testing.T, s ChainStore, ns namespace.Name) audit.CheckResult {
	t.Helper()

	got, err := s.Check(t.Context(), ns)
	if err != nil {
		t.Fatalf("check %s: %v", ns, err)
	}

	return got
}

// wantValid fails the test unless got is valid.
func wantValid(t *testing.T, got audit.CheckResult) {
	t.Helper()

	if !got.Valid {
		t.Fatalf("check: got %+v, want valid", got)
	}
}

// wantInvalidAt fails the test unless got is invalid at seq.
func wantInvalidAt(t *testing.T, got audit.CheckResult, seq int64) {
	t.Helper()

	if got.Valid || got.BadSequence != seq {
		t.Fatalf("check: got %+v, want invalid at sequence %d", got, seq)
	}
}

// listScope answers every entry of ns, oldest first.
func listScope(t *testing.T, s ChainStore, ns namespace.Name) []audit.Entry {
	t.Helper()

	listing, err := s.List(t.Context(), ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list %s: %v", ns, err)
	}

	out := make([]audit.Entry, len(listing.Entries))
	for i := range listing.Entries {
		out[len(out)-1-i] = listing.Entries[i]
	}

	return out
}

func testChainStoppedWorkerOff(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)
	tl.stoppedWorker(audit.ChainStateOff, audit.ChainStateOn)
}

func testChainStoppedWorkerOn(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)
	tl.migrate(audit.ChainStateOff)
	tl.stoppedWorker(audit.ChainStateOn, audit.ChainStateOff)
}

// stoppedWorker runs an approved change to state to, and then runs it again as a
// worker that stopped before its first read. In the first repeat an instance waits
// for another change, and in the second a later change to opposite ended. No repeat
// may change the record or write an entry.
func (tl *timeline) stoppedWorker(to, opposite audit.ChainState) {
	tl.t.Helper()

	started := audit.ChangeOf(tl.record())
	change := audit.ChainChange{At: tl.tick(), By: "alice", To: to}
	fences := []namespace.Fence{tl.ns.Fence(), audit.ServerFence()}

	repeat := func(name string, want error) {
		rec, entries := tl.record(), len(listScope(tl.t, tl.s, tl.ns.Name))

		if err := audit.MigrateChain(tl.t.Context(), tl.s, fences, change, started); !errors.Is(err, want) {
			tl.t.Errorf("%s: err = %v, want %v", name, err, want)
		}

		if got := tl.record(); got != rec {
			tl.t.Errorf("%s: record = %+v, want %+v", name, got, rec)
		}

		if got := len(listScope(tl.t, tl.s, tl.ns.Name)); got != entries {
			tl.t.Errorf("%s: %d entries, want %d", name, got, entries)
		}
	}

	tl.approve(change)

	if err := audit.MigrateChain(tl.t.Context(), tl.s, fences, change, started); err != nil {
		tl.t.Fatalf("migrate the chain %s: %v", to, err)
	}

	waiting := tl.record()
	waiting.Pending = true

	if err := StoreRecord(tl.t.Context(), tl.s, waiting); err != nil {
		tl.t.Fatalf("store the wait of another instance: %v", err)
	}

	repeat("repeat while an instance waits", nil)
	tl.migrate(opposite)
	repeat("repeat after a later change", audit.ErrChainRecordChanged)
}

// record returns the chain record of the store.
func (tl *timeline) record() audit.ChainRecord {
	tl.t.Helper()

	rec, err := tl.s.ChainRecord(tl.t.Context())
	if err != nil {
		tl.t.Fatalf("read the chain record: %v", err)
	}

	return rec
}

func testChainStepChanges(t *testing.T, ts ChainTestStore) {
	t.Helper()

	s := ts.Store
	ns := newNamespace(t, s)
	entry := newEntry(ns.Name, "admin", "denial", now())
	server := newServerEntry("admin", "denial")
	for _, e := range []*audit.Entry{&entry, &server} {
		e.Outcome = audit.OutcomeDenied
		e.Reason = "unknown approval"
		e.Changes = []audit.Change{
			{Key: "callReason", New: strings.Repeat("é", audit.MaxReasonLen), Old: nil, Layer: "", TakesEffect: ""},
		}
	}

	base := serverEntryCount(t, s)
	appendEntry(t, s, ns.Fence(), entry)
	if _, err := s.AppendServer(t.Context(), server); err != nil {
		t.Fatal("server append refused a valid call reason")
	}

	before := listScope(t, s, ns.Name)
	serverBefore := listScope(t, s, audit.ServerScope)
	if len(before) != 1 || len(serverBefore) != base+1 {
		t.Fatal("want one denial per scope")
	}

	for _, tc := range hostileStepChanges() {
		bad := entry
		bad.Changes = []audit.Change{
			{Key: "notes", New: "one\ntwo\tthree", Old: nil, Layer: "", TakesEffect: ""},
			{Key: tc.key, New: tc.value, Old: tc.old, Layer: "", TakesEffect: ""},
		}
		got, err := s.Append(t.Context(), ns.Fence(), bad)
		checkStepRefusal(t, tc, "", err, got)

		checkConditionalStepRefusal(t, s, ns.Fence(), bad, tc)

		badServer := server
		badServer.Changes = bad.Changes
		got, err = s.AppendServer(t.Context(), badServer)
		checkStepRefusal(t, tc, "audit entry: ", err, got)

		if !reflect.DeepEqual(listScope(t, s, ns.Name), before) ||
			!reflect.DeepEqual(listScope(t, s, audit.ServerScope), serverBefore) {
			t.Fatalf("%s: refusal changed the chain", tc.name)
		}
	}

	checkStoredReason(t, s, before, entry.Changes)
	checkStoredReason(t, s, serverBefore, server.Changes)

	checkReservedWrites(t, s, ns.Fence(), entry, server)
	if !reflect.DeepEqual(listScope(t, s, ns.Name), before) ||
		!reflect.DeepEqual(listScope(t, s, audit.ServerScope), serverBefore) {
		t.Fatal("reserved change modified a chain")
	}
}

func checkStoredReason(t *testing.T, s ChainStore, rows []audit.Entry, changes []audit.Change) {
	t.Helper()

	last := rows[len(rows)-1]
	if last.Reason != "unknown approval" || last.Outcome != audit.OutcomeDenied ||
		!reflect.DeepEqual(last.Changes, changes) {
		t.Fatal("stored call reason differs from the input")
	}
	checkValidChain(t, rows)
	wantValid(t, check(t, s, last.Namespace))
}

func checkReservedWrites(t *testing.T, s ChainStore, fence namespace.Fence, entry, server audit.Entry) {
	t.Helper()

	entry.Changes = append(entry.Changes, stepLink(1)...)
	server.Changes = entry.Changes
	got, err := s.Append(t.Context(), fence, entry)
	checkReservedStep(t, got, err)
	got, err = s.AppendServer(t.Context(), server)
	checkReservedStep(t, got, err)
	conditional, ok := s.(audit.ConditionalAppender)
	if !ok {
		t.Fatal("store does not implement audit.ConditionalAppender")
	}
	got, appended, err := conditional.AppendIfNewestDiffers(t.Context(), fence, entry, func(audit.Entry, bool) bool {
		return true
	})
	checkReservedStep(t, got, err)
	if appended {
		t.Fatal("conditional append reported a reserved change")
	}
}

func checkReservedStep(t *testing.T, got audit.Entry, err error) {
	t.Helper()

	const want = "invalid audit entry: reserved stepEntry change"
	if !errors.Is(err, audit.ErrInvalidEntry) || !reflect.ValueOf(got).IsZero() ||
		(err.Error() != want && err.Error() != "transaction: "+want) {
		t.Fatal("want refusal of the reserved change and no entry")
	}
}

func checkConditionalStepRefusal(
	t *testing.T, s ChainStore, fence namespace.Fence, e audit.Entry, tc hostileStepChange,
) {
	t.Helper()

	ca, ok := s.(audit.ConditionalAppender)
	if !ok {
		t.Fatal("store does not implement audit.ConditionalAppender")
	}

	got, appended, err := ca.AppendIfNewestDiffers(t.Context(), fence, e, func(audit.Entry, bool) bool {
		t.Errorf("%s: compared an invalid entry", tc.name)
		return true
	})
	checkStepRefusal(t, tc, "audit entry: ", err, got)
	if appended {
		t.Errorf("%s: reported an append", tc.name)
	}
}

func batchFor(scope namespace.Name) []audit.Entry {
	entries := []audit.Entry{
		newEntry(scope, "admin", "first", now()),
		newEntry(scope, "admin", "last", now()),
	}
	if scope == audit.ServerScope {
		entries = []audit.Entry{newServerEntry("admin", "first"), newServerEntry("admin", "last")}
	}
	return entries
}

func writeBatch(
	ctx context.Context,
	s audit.MultiAppender,
	fence namespace.Fence,
	entries []audit.Entry,
) ([]audit.Entry, error) {
	if fence.Namespace == audit.ServerScope {
		return s.AppendServerAll(ctx, entries)
	}
	return s.AppendAll(ctx, fence, entries)
}

func batchFences(t *testing.T, s ChainStore) []namespace.Fence {
	t.Helper()

	return []namespace.Fence{newNamespace(t, s).Fence(), {Namespace: audit.ServerScope, FailoverVersion: 0}}
}

func testBatchWrites(t *testing.T, ts ChainTestStore) {
	t.Helper()

	second := ts.Store
	if ts.Reopen != nil {
		second = ts.Reopen(t)
	}
	for _, fence := range batchFences(t, ts.Store) {
		checkBatchWrites(t, ts.Store, second, fence)
	}
}

func checkBatchWrites(t *testing.T, s, second ChainStore, fence namespace.Fence) {
	t.Helper()

	base := len(listScope(t, s, fence.Namespace))
	start := make(chan struct{})
	stores := []ChainStore{s, second, s, second}
	results := make([][]audit.Entry, len(stores))
	singles := make([]audit.Entry, len(stores))
	var wg sync.WaitGroup
	for i, store := range stores {
		wg.Go(func() {
			<-start
			results[i] = concurrentBatch(t, store, fence, strconv.Itoa(i))
		})
		// A single append runs at the same time as the batches. It must
		// not take a sequence number between the entries of one batch.
		wg.Go(func() {
			<-start
			singles[i] = concurrentSingle(t, store, fence, "single"+strconv.Itoa(i))
		})
	}
	close(start)
	wg.Wait()

	rows := listScope(t, s, fence.Namespace)
	if len(rows) != base+3*len(stores) {
		t.Fatal("want two new entries per batch and one per single append")
	}
	checkStoredSingles(t, rows, base, singles)
	for _, result := range results {
		for i := range result {
			e := result[i]
			if e.Namespace != fence.Namespace || e.FenceVersion != fence.FailoverVersion ||
				e.Sequence <= int64(
					base,
				) || e.Sequence > int64(len(rows)) || !reflect.DeepEqual(rows[e.Sequence-1], e) {
				t.Fatal("returned entry differs from the stored entry")
			}
		}
	}
	checkValidChain(t, rows)
	wantValid(t, check(t, s, fence.Namespace))
}

func checkStoredSingles(t *testing.T, rows []audit.Entry, base int, singles []audit.Entry) {
	t.Helper()

	for i := range singles {
		seq := singles[i].Sequence
		if seq <= int64(base) || seq > int64(len(rows)) || !reflect.DeepEqual(rows[seq-1], singles[i]) {
			t.Fatal("single entry differs from the stored entry")
		}
	}
}

func concurrentSingle(t *testing.T, store ChainStore, fence namespace.Fence, id string) audit.Entry {
	t.Helper()

	e := batchFor(fence.Namespace)[0]
	e.RequestID = id
	var got audit.Entry
	var err error
	if fence.Namespace == audit.ServerScope {
		got, err = store.AppendServer(t.Context(), e)
	} else {
		got, err = store.Append(t.Context(), fence, e)
	}
	if err != nil || got.RequestID != id {
		t.Error("want the single entry stored")
	}
	return got
}

func concurrentBatch(t *testing.T, store ChainStore, fence namespace.Fence, id string) []audit.Entry {
	t.Helper()

	entries := batchFor(fence.Namespace)
	entries[0].RequestID, entries[1].RequestID = id+"a", id+"b"
	entries[1].At = now().Add(-chainStep)
	entries[1].Sequence, entries[1].FenceVersion = 99, 99
	entries[1].Hash, entries[1].PrevHash = "wrong", "wrong"
	got, err := writeBatch(t.Context(), store, fence, entries)
	if err != nil || len(got) != 2 || got[1].Sequence != got[0].Sequence+1 ||
		got[0].RequestID != id+"a" || got[1].RequestID != id+"b" ||
		entries[1].Sequence != 99 || got[1].At.Before(got[0].At) {
		t.Error("want two consecutive entries in input order")
	}
	return got
}

func refuseBatch(t *testing.T, s ChainStore, fence namespace.Fence, entries []audit.Entry, want error) {
	t.Helper()

	before := listScope(t, s, fence.Namespace)
	got, err := writeBatch(t.Context(), s, fence, entries)
	if got != nil || !errors.Is(err, want) || err.Error() != want.Error() {
		t.Fatal("want the batch refusal and no entries")
	}
	if !reflect.DeepEqual(before, listScope(t, s, fence.Namespace)) {
		t.Fatal("refusal changed the audit log")
	}
}

func testBatchInvalid(t *testing.T, ts ChainTestStore) {
	t.Helper()

	fences := batchFences(t, ts.Store)
	for i, fence := range fences {
		other := fences[1-i].Namespace
		before := listScope(t, ts.Store, other)
		entries := batchFor(fence.Namespace)
		entries[1] = batchFor(other)[1]
		refuseBatch(t, ts.Store, fence, entries, audit.ErrInvalidEntry)
		if !reflect.DeepEqual(before, listScope(t, ts.Store, other)) {
			t.Fatal("mixed batch changed the other scope")
		}

		entries = batchFor(fence.Namespace)
		for _, tc := range hostileStepChanges() {
			bad := entries[1]
			bad.Changes = []audit.Change{{Key: tc.key, New: tc.value, Old: tc.old, Layer: "", TakesEffect: ""}}
			refuseBatch(t, ts.Store, fence, []audit.Entry{entries[0], bad}, audit.ErrInvalidEntry)
			if tc.key == "callReason" && tc.old == nil {
				bad = entries[1]
				bad.Reason = tc.value
				refuseBatch(t, ts.Store, fence, []audit.Entry{entries[0], bad}, audit.ErrInvalidEntry)
			}
		}
		entries[1].Changes = stepLink(1)
		refuseBatch(t, ts.Store, fence, entries, audit.ErrInvalidEntry)
		checkBatchSize(t, ts.Store, fence)
	}
}

// checkBatchSize refuses an empty batch and a batch of one entry more than
// audit.MaxBatchEntries. Each refusal writes nothing.
func checkBatchSize(t *testing.T, s ChainStore, fence namespace.Fence) {
	t.Helper()

	refuseBatch(t, s, fence, nil, audit.ErrInvalidEntry)
	refuseBatch(t, s, fence, []audit.Entry{}, audit.ErrInvalidEntry)
	large := make([]audit.Entry, 0, audit.MaxBatchEntries+1)
	for i := range audit.MaxBatchEntries + 1 {
		large = append(large, batchFor(fence.Namespace)[0])
		large[i].RequestID = "large" + strconv.Itoa(i)
	}
	refuseBatch(t, s, fence, large, audit.ErrInvalidEntry)
}

func testBatchFence(t *testing.T, ts ChainTestStore) {
	t.Helper()

	fence := newNamespace(t, ts.Store).Fence()
	bumper, ok := ts.Store.(fenceBumper)
	if !ok {
		t.Fatal("store cannot change the fence")
	}
	if _, err := bumper.BumpFailoverVersions(t.Context()); err != nil {
		t.Fatal("change the fence")
	}
	refuseBatch(t, ts.Store, fence, batchFor(fence.Namespace), namespace.ErrFenced)
	fence.FailoverVersion++
	mixed := batchFor(fence.Namespace)
	mixed[1] = newEntry("missing", "admin", "last", now())
	refuseBatch(t, ts.Store, fence, mixed, audit.ErrInvalidEntry)
	fence.Namespace = "missing"
	refuseBatch(t, ts.Store, fence, batchFor(fence.Namespace), namespace.ErrNotFound)
	before := listScope(t, ts.Store, audit.ServerScope)
	server := namespace.Fence{Namespace: audit.ServerScope, FailoverVersion: 0}
	got, err := ts.Store.AppendAll(t.Context(), server, batchFor(audit.ServerScope))
	if got != nil || !errors.Is(err, audit.ErrInvalidEntry) || err.Error() != audit.ErrInvalidEntry.Error() ||
		!reflect.DeepEqual(before, listScope(t, ts.Store, audit.ServerScope)) {
		t.Fatal("namespace append accepted the server scope")
	}
}

func testBatchMissingState(t *testing.T, ts ChainTestStore) {
	t.Helper()

	fences := batchFences(t, ts.Store)
	ts.DeleteChainState(t)
	for _, fence := range fences {
		refuseBatch(t, ts.Store, fence, batchFor(fence.Namespace), audit.ErrChainStateMissing)
	}
}

func testBatchCorrupt(t *testing.T, ts ChainTestStore) {
	t.Helper()

	for _, fence := range batchFences(t, ts.Store) {
		entries := batchFor(fence.Namespace)
		got, err := writeBatch(t.Context(), ts.Store, fence, entries)
		if err != nil || len(got) != len(entries) {
			t.Fatal("seed audit chain")
		}
		seq := got[1].Sequence
		ts.TamperEntry(t, fence.Namespace, seq, "tool", "read")
		got, err = writeBatch(t.Context(), ts.Store, fence, entries)
		if got != nil || !errors.Is(err, audit.ErrInvalidOrigin) || err.Error() != audit.ErrInvalidOrigin.Error() {
			t.Fatal("want refusal of a partial origin")
		}
		ts.TamperEntry(t, fence.Namespace, seq, "tool", "")
		if int64(len(listScope(t, ts.Store, fence.Namespace))) != seq {
			t.Fatal("corrupt predecessor permitted an append")
		}
	}
}

func testBatchExhausted(t *testing.T, ts ChainTestStore) {
	t.Helper()

	for _, fence := range batchFences(t, ts.Store) {
		entries := batchFor(fence.Namespace)
		got, err := writeBatch(t.Context(), ts.Store, fence, entries[:1])
		if err != nil || len(got) != 1 {
			t.Fatal("seed audit chain")
		}
		seq := got[0].Sequence
		for _, tail := range []int64{math.MaxInt64 - 2, math.MaxInt64} {
			ts.TamperEntry(t, fence.Namespace, seq, "sequence", strconv.FormatInt(tail, 10))
			seq = tail
			before := listScope(t, ts.Store, fence.Namespace)
			got, err = writeBatch(t.Context(), ts.Store, fence, entries)
			if got != nil || err == nil || err.Error() != "write audit batch" ||
				!reflect.DeepEqual(before, listScope(t, ts.Store, fence.Namespace)) {
				t.Fatal("exhausted sequence must roll back the batch")
			}
			last, found, readErr := ts.Store.LastEntry(t.Context(), fence.Namespace)
			if readErr != nil || !found || last.Sequence != tail {
				t.Fatal("exhausted sequence changed the last entry")
			}
		}
	}
}

func testBatchRollback(t *testing.T, ts ChainTestStore) {
	t.Helper()

	fences := batchFences(t, ts.Store)
	ts.FailLastInsert(t)
	for _, fence := range fences {
		entries := batchFor(fence.Namespace)
		before := listScope(t, ts.Store, fence.Namespace)
		got, err := writeBatch(t.Context(), ts.Store, fence, entries)
		if got != nil || err == nil || err.Error() != "write audit batch" ||
			!reflect.DeepEqual(before, listScope(t, ts.Store, fence.Namespace)) {
			t.Fatal("last insert failure must roll back the batch")
		}
		entries[1].RequestID = "retry"
		got, err = writeBatch(t.Context(), ts.Store, fence, entries)
		if err != nil || len(got) != 2 || got[0].Sequence != int64(len(before))+1 {
			t.Fatal("retry after rollback did not reuse the next sequence")
		}
		checkValidChain(t, listScope(t, ts.Store, fence.Namespace))
	}
}

func stepLink(seq int) []audit.Change {
	return []audit.Change{{Key: "stepEntry", New: strconv.Itoa(seq), Old: nil, Layer: "", TakesEffect: ""}}
}

func checkStepRefusal(t *testing.T, tc hostileStepChange, prefix string, err error, got audit.Entry) {
	t.Helper()

	if !errors.Is(err, audit.ErrInvalidEntry) || !reflect.ValueOf(got).IsZero() {
		t.Errorf("%s: want ErrInvalidEntry and no entry", tc.name)
		return
	}

	want := "invalid audit entry: invalid " + tc.key + " change"
	if tc.name == "CR" || tc.name == "separator" || tc.name == "override" || tc.name == "invalid UTF-8" {
		want = "invalid audit entry: change \"callReason\" holds text that is not valid or has a hidden character"
	}

	if err.Error() != prefix+want {
		t.Errorf("%s: unexpected error text", tc.name)
	}
}

type hostileStepChange struct {
	name, key, value string
	old              *string
}

func hostileStepChanges() []hostileStepChange {
	return []hostileStepChange{
		{"CR", "callReason", "a\rb", nil},
		{"LF", "callReason", "a\nb", nil},
		{"tab", "callReason", "a\tb", nil},
		{"separator", "callReason", "a\u2028b", nil},
		{"override", "callReason", "a\u202eb", nil},
		{"too long", "callReason", strings.Repeat("é", audit.MaxReasonLen+1), nil},
		{"invalid UTF-8", "callReason", "a\xffb", nil},
		{"old reason", "callReason", "read", new("")},
		{"empty", "stepEntry", "", nil},
		{"zero", "stepEntry", "0", nil},
		{"negative", "stepEntry", "-1", nil},
		{"plus", "stepEntry", "+1", nil},
		{"leading zero", "stepEntry", "01", nil},
		{"letter", "stepEntry", "x", nil},
		{"space", "stepEntry", " 1", nil},
		{"overflow", "stepEntry", "9223372036854775808", nil},
		{"old step", "stepEntry", "1", new("")},
	}
}

func testChainUserAgentLimit(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	fence := tl.ns.Fence()
	first := newEntry(tl.ns.Name, "admin", "at-limit", tl.tick())
	first.UserAgent = strings.Repeat("a", audit.MaxUserAgentLen-len("é")) + "é"
	head := appendEntry(t, ts.Store, fence, first)
	checkFirstEntry(t, head)

	over := newEntry(tl.ns.Name, "admin", "over-limit", tl.tick())
	over.UserAgent = first.UserAgent + "x"

	if _, err := ts.Store.Append(t.Context(), fence, over); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("append user agent one byte over limit: got %v, want ErrInvalidEntry", err)
	}

	got := listScope(t, ts.Store, tl.ns.Name)
	if len(got) != 1 || got[0].Hash != head.Hash || got[0].Sequence != head.Sequence {
		t.Fatal("refusal changed the chain head")
	}

	if got[0].UserAgent != first.UserAgent {
		t.Fatal("stored user agent differs at the byte limit")
	}

	next := tl.append(1)[0]
	checkValidChain(t, []audit.Entry{head, next})
	wantValid(t, check(t, ts.Store, tl.ns.Name))
}

// testChainFieldLimit checks that the store itself refuses a text field over
// MaxFieldLen, and that the next entry links to the head from before the
// refusal.
func testChainFieldLimit(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	fence := tl.ns.Fence()
	head := tl.append(1)[0]

	over := newEntry(tl.ns.Name, "admin", "over-limit", tl.tick())
	over.Object = strings.Repeat("a", audit.MaxFieldLen+1)

	if _, err := ts.Store.Append(t.Context(), fence, over); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("append an object over the limit: err = %v, want ErrInvalidEntry", err)
	}

	got := listScope(t, ts.Store, tl.ns.Name)
	if len(got) != 1 || got[0].Hash != head.Hash || got[0].Sequence != head.Sequence {
		t.Fatal("the refusal changed the chain head")
	}

	next := tl.append(1)[0]
	checkValidChain(t, []audit.Entry{head, next})
	wantValid(t, check(t, ts.Store, tl.ns.Name))
}

func testChainDefaultOn(t *testing.T, ts ChainTestStore) {
	t.Helper()

	rec, err := ts.Store.ChainRecord(t.Context())
	if err != nil {
		t.Fatalf("chain record: %v", err)
	}

	if rec.State != audit.ChainStateOn || rec.Pending || rec.LogReplaced {
		t.Fatalf("chain record of a new store: got %+v, want on", rec)
	}

	tl := newTimeline(t, ts.Store)
	entries := tl.append(2)

	if entries[0].Hash == "" || entries[0].PrevHash != "" || entries[1].PrevHash != entries[0].Hash {
		t.Fatalf("entries of a new store: got %+v, want a chain from the first entry", entries)
	}

	wantValid(t, check(t, ts.Store, tl.ns.Name))
}

func testChainStateMissing(t *testing.T, ts ChainTestStore) {
	t.Helper()

	ts.DeleteChainState(t)

	if _, err := ts.Store.ChainRecord(t.Context()); !errors.Is(err, audit.ErrChainStateMissing) {
		t.Fatalf("chain record without a row: err = %v, want ErrChainStateMissing", err)
	}
}

func testChainEnd(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(2)
	tl.migrate(audit.ChainStateOff)
	later := tl.append(2)

	got := listScope(t, ts.Store, tl.ns.Name)
	end := got[2]

	if end.Action != audit.ActionEndChain || end.Subject != "alice" || end.Hash == "" || end.PrevHash != got[1].Hash {
		t.Fatalf("end entry: got %+v, want a chained end entry by alice linked to sequence 2", end)
	}

	if later[0].Hash != "" || later[1].Hash != "" {
		t.Fatalf("entries after the end: got %+v, want no hash", later)
	}

	rec, err := ts.Store.ChainRecord(t.Context())
	if err != nil {
		t.Fatalf("chain record: %v", err)
	}

	if rec.State != audit.ChainStateOff || rec.ChangedBy != "alice" || rec.ChangedAt.IsZero() {
		t.Fatalf("chain record after the end: got %+v, want off by alice", rec)
	}

	wantValid(t, check(t, ts.Store, tl.ns.Name))
	wantValid(t, check(t, ts.Store, audit.ServerScope))
}

func testChainStartDigest(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(2)
	tl.migrate(audit.ChainStateOff)
	tl.append(2)
	tl.migrate(audit.ChainStateOn)
	tl.append(2)

	got := listScope(t, ts.Store, tl.ns.Name)

	var digest audit.Digest
	for i := range 5 {
		digest.Add(got[i], audit.EncodeChanges(got[i].Changes))
	}

	start := got[5]
	if start.Action != audit.ActionStartChain || start.PrevHash != "" || start.Hash == "" ||
		audit.EncodeChanges(start.Changes) != audit.EncodeChanges(audit.StartChanges(&digest)) {
		t.Fatalf("start entry: got %+v, want the digest %s of 5 entries", start, digest.Sum())
	}

	if got[6].PrevHash != start.Hash {
		t.Fatalf("entry after the start: got %+v, want a link to the start entry", got[6])
	}

	wantValid(t, check(t, ts.Store, tl.ns.Name))
	wantValid(t, check(t, ts.Store, audit.ServerScope))
}

func testChainChangedBeforeStart(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)
	tl.migrate(audit.ChainStateOff)
	tl.append(1)
	tl.migrate(audit.ChainStateOn)

	// Entry 3 holds no hash, so only the digest of the start entry at
	// sequence 4 protects it.
	ts.TamperEntry(t, tl.ns.Name, 3, "subject", "mallory")

	wantInvalidAt(t, check(t, ts.Store, tl.ns.Name), 4)
}

func testChainChangedHashedBeforeStart(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(2)
	tl.migrate(audit.ChainStateOff)
	tl.migrate(audit.ChainStateOn)

	// Entry 1 holds a hash, so the check finds the changed field at
	// sequence 1, before it compares the digest.
	ts.TamperEntry(t, tl.ns.Name, 1, "subject", "mallory")

	wantInvalidAt(t, check(t, ts.Store, tl.ns.Name), 1)
}

func testChainStrippedInside(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(3)
	strip(t, ts, tl.ns.Name, 2)

	wantInvalidAt(t, check(t, ts.Store, tl.ns.Name), 2)
}

func testChainEndRenamed(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)
	tl.migrate(audit.ChainStateOff)
	tl.append(1)

	// Without its action, the end entry no longer ends the chain, so the
	// entry after it must hold a hash. Its hash fails first.
	ts.TamperEntry(t, tl.ns.Name, 2, "action", "unit:decrypt")

	wantInvalidAt(t, check(t, ts.Store, tl.ns.Name), 2)
}

func testChainScopeAfterOff(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)

	// The server scope holds an entry, acme none: the migration ends the
	// chain of the server scope only.
	if _, err := ts.Store.AppendServer(t.Context(), newServerEntry("admin", "req-0")); err != nil {
		t.Fatalf("append server entry: %v", err)
	}

	tl.migrate(audit.ChainStateOff)
	tl.append(2)

	wantValid(t, check(t, ts.Store, tl.ns.Name))
}

func testChainScopeBeforeOff(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.migrate(audit.ChainStateOff)
	tl.append(2)

	// Someone moves the first entry of acme to a time before the chain went
	// off: then acme existed while the chain was on, and needs a chain.
	ts.TamperEntry(t, tl.ns.Name, 1, "at_ms", strconv.FormatInt(now().Add(-time.Hour).UnixMilli(), 10))

	wantInvalidAt(t, check(t, ts.Store, tl.ns.Name), 1)
}

func testChainEndedWhileOn(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)
	tl.migrate(audit.ChainStateOff)

	// Someone writes the state on without the start entries of a migration.
	rec := audit.ChainRecord{
		ChangedAt:          tl.tick(),
		ChangedBy:          "mallory",
		State:              audit.ChainStateOn,
		Pending:            false,
		EnteredMaintenance: false,
		MigratingAt:        time.Time{},
		LogReplaced:        false,
	}
	if err := StoreRecord(t.Context(), ts.Store, rec); err != nil {
		t.Fatalf("save chain record: %v", err)
	}

	wantInvalidAt(t, check(t, ts.Store, tl.ns.Name), 2)
}

func testChainOpenWhileOff(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(2)

	// Someone writes the state off without the end entries of a migration.
	rec := audit.ChainRecord{
		ChangedAt:          tl.tick(),
		ChangedBy:          "mallory",
		State:              audit.ChainStateOff,
		Pending:            false,
		EnteredMaintenance: false,
		MigratingAt:        time.Time{},
		LogReplaced:        false,
	}
	if err := StoreRecord(t.Context(), ts.Store, rec); err != nil {
		t.Fatalf("save chain record: %v", err)
	}

	wantInvalidAt(t, check(t, ts.Store, tl.ns.Name), 2)
}

func testChainRowBelowOne(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(2)
	ts.TamperEntry(t, tl.ns.Name, 1, "sequence", "0")

	wantInvalidAt(t, check(t, ts.Store, tl.ns.Name), 0)
}

func testChainLogAgrees(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)

	scopes := []namespace.Name{tl.ns.Name, audit.ServerScope}

	agrees := func(state audit.ChainState) bool {
		t.Helper()

		ok, err := audit.LogAgrees(t.Context(), ts.Store, scopes, state)
		if err != nil {
			t.Fatalf("log agrees: %v", err)
		}

		return ok
	}

	if !agrees(audit.ChainStateOn) || agrees(audit.ChainStateOff) {
		t.Fatal("a chained log: want agreement with on only")
	}

	tl.migrate(audit.ChainStateOff)

	if agrees(audit.ChainStateOn) || !agrees(audit.ChainStateOff) {
		t.Fatal("a log after an end entry: want agreement with off only")
	}

	tl.append(1)

	if agrees(audit.ChainStateOn) || !agrees(audit.ChainStateOff) {
		t.Fatal("a log with an entry without a hash: want agreement with off only")
	}
}

func testChainMigrateTwice(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(2)

	// A chained scope gets a start entry too: only a start entry as the
	// last entry makes the marker done. A second start entry is not
	// written.
	for i, want := range []bool{true, false} {
		e := newEntry(tl.ns.Name, "alice", "req-start-"+strconv.Itoa(i), tl.tick())
		e.Action = audit.ActionStartChain

		wrote, err := ts.Store.StartChain(t.Context(), tl.ns.Fence(), e)
		if err != nil || wrote != want {
			t.Fatalf("start entry %d in a chained scope: wrote %v, %v; want %v", i, wrote, err, want)
		}
	}

	tl.migrate(audit.ChainStateOff)
	tl.migrate(audit.ChainStateOff)

	if got := listScope(t, ts.Store, tl.ns.Name); len(got) != 4 {
		t.Fatalf("entries after two migrations off: got %d, want 4", len(got))
	}

	tl.migrate(audit.ChainStateOn)
	tl.migrate(audit.ChainStateOn)

	if got := listScope(t, ts.Store, tl.ns.Name); len(got) != 5 {
		t.Fatalf("entries after two migrations on: got %d, want 5", len(got))
	}

	if got := check(t, ts.Store, tl.ns.Name); !got.Valid {
		t.Fatalf("check after the migrations: got %+v, want valid", got)
	}

	// The server scope holds the entries of the install, so a fresh
	// namespace scope is the scope without entries here.
	empty := otherNamespace(t, ts.Store)

	end := newEntry(empty.Name, "alice", "req-end", tl.tick())
	end.Action = audit.ActionEndChain

	if wrote, err := ts.Store.EndChain(t.Context(), empty.Fence(), end); err != nil || wrote {
		t.Fatalf("end entry in an empty scope: wrote %v, %v; want no entry", wrote, err)
	}
}

func testChainConcurrentEnds(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)

	const workers = 4

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		wrote int
	)

	for i := range workers {
		e := newEntry(tl.ns.Name, "alice", "req-end-"+strconv.Itoa(i), tl.tick())
		e.Action = audit.ActionEndChain

		wg.Go(func() {
			ok, err := ts.Store.EndChain(t.Context(), tl.ns.Fence(), e)

			mu.Lock()
			defer mu.Unlock()

			if err == nil && ok {
				wrote++
			}
		})
	}

	wg.Wait()

	if wrote != 1 {
		t.Fatalf("end entries written: got %d, want 1", wrote)
	}

	if got := listScope(t, ts.Store, tl.ns.Name); len(got) != 2 {
		t.Fatalf("entries: got %d, want 2", len(got))
	}
}

// fenceBumper increments the failover version of every namespace, as a
// forced failover or a restore does. Both SQL stores implement it.
type fenceBumper interface {
	BumpFailoverVersions(ctx context.Context) (int64, error)
}

func testChainFenceVersion(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)

	if first := tl.append(1)[0]; first.FenceVersion != 1 {
		t.Fatalf("entry at failover version 1: fence version %d, want 1", first.FenceVersion)
	}

	server, err := ts.Store.AppendServer(t.Context(), newServerEntry("admin", "req-server"))
	if err != nil || server.FenceVersion != 0 {
		t.Fatalf("server entry = fence version %d, %v; want 0", server.FenceVersion, err)
	}

	bumper, ok := ts.Store.(fenceBumper)
	if !ok {
		t.Skip("the store cannot increment failover versions")
	}

	if _, err := bumper.BumpFailoverVersions(t.Context()); err != nil {
		t.Fatalf("increment failover versions: %v", err)
	}

	tl.ns.FailoverVersion++

	if second := tl.append(1)[0]; second.FenceVersion != 2 {
		t.Fatalf("entry after a failover: fence version %d, want 2", second.FenceVersion)
	}

	got := listScope(t, ts.Store, tl.ns.Name)
	if len(got) != 2 || got[0].FenceVersion != 1 || got[1].FenceVersion != 2 {
		t.Fatalf("listed fence versions: got %+v, want 1 and 2", got)
	}

	wantValid(t, check(t, ts.Store, tl.ns.Name))

	ts.TamperEntry(t, tl.ns.Name, 1, "fence_version", "3")

	if res := check(t, ts.Store, tl.ns.Name); res.Valid || res.BadSequence != 1 {
		t.Fatalf("check after a changed fence version: got %+v, want invalid at 1", res)
	}
}

// testStoreRefusesPartialOriginRow proves that a stored row with a tool but
// no agent run and no agent session does not read back as an entry: the
// read refuses it with ErrInvalidOrigin, in the list and in the check.
func testStoreRefusesPartialOriginRow(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(2)

	ts.TamperEntry(t, tl.ns.Name, 1, "tool", "read")

	_, err := ts.Store.List(t.Context(), tl.ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if !errors.Is(err, audit.ErrInvalidOrigin) {
		t.Fatalf("list with a partial origin row = %v, want audit.ErrInvalidOrigin", err)
	}
}

// testChainCheckPassesEntriesWithoutBlock proves that an entry with a nil
// Origin hashes as on main (no block, ADR 380 decision 2), and that the
// chain check passes a chain of such entries.
func testChainCheckPassesEntriesWithoutBlock(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)

	appended := tl.append(2)
	for i := range appended {
		if appended[i].HasAgentBlock() {
			t.Fatalf("entry %d without agent data has an agent block", appended[i].Sequence)
		}

		if got, want := audit.ComputeHash(appended[i], appended[i].PrevHash), appended[i].Hash; got != want {
			t.Fatalf("entry %d hashes to %s, want stored %s", appended[i].Sequence, got, want)
		}
	}

	wantValid(t, check(t, ts.Store, tl.ns.Name))
}

// testChainCheckPassesOldChain proves that a chain stored before the agent
// block existed still passes the check: entries with no agent data hash
// exactly as before, and the check covers entries with and without the
// block in one chain.
func testChainCheckPassesOldChain(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)

	old := tl.append(2)
	for i := range old {
		if old[i].HasAgentBlock() {
			t.Fatalf("entry %d without agent data has an agent block", old[i].Sequence)
		}
	}

	withAgent := newEntry(tl.ns.Name, "admin", "req-agent", tl.tick())
	withAgent.Channel = audit.ChannelAgent
	withAgent.Origin = mustOrigin(
		t,
		audit.OriginArgs{
			Run:          "run-1",
			Session:      "run-1",
			Tool:         "",
			ArgsDigest:   "",
			BreakGlass:   false,
			SecretStage:  "",
			DelegationID: "",
		},
	)
	appendEntry(t, ts.Store, tl.ns.Fence(), withAgent)

	wantValid(t, check(t, ts.Store, tl.ns.Name))

	got := listScope(t, ts.Store, tl.ns.Name)
	if len(got) != 3 {
		t.Fatalf("entries: got %d, want 3", len(got))
	}

	checkValidChain(t, got)
}

// blockEntry returns an entry with an agent block.
func blockEntry(t *testing.T, tl *timeline) audit.Entry {
	t.Helper()

	e := newEntry(tl.ns.Name, "admin", "req-block", tl.tick())
	e.Channel = audit.ChannelAgent
	e.Origin = mustOrigin(t, audit.OriginArgs{
		Run: "run-1", Session: "run-1", Tool: "", ArgsDigest: "", BreakGlass: false, SecretStage: "",
		DelegationID: "",
	})

	return e
}

// appendBlockEntry appends one entry with an agent block and answers its
// sequence.
func appendBlockEntry(t *testing.T, ts ChainTestStore, tl *timeline) int64 {
	t.Helper()

	return appendEntry(t, ts.Store, tl.ns.Fence(), blockEntry(t, tl)).Sequence
}

// testAuditTamperedBlockFailsCheck proves that one changed byte of the agent
// block fails the chain check at the sequence of the entry.
func testAuditTamperedBlockFailsCheck(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)
	seq := appendBlockEntry(t, ts, tl)
	tl.append(1)

	wantValid(t, check(t, ts.Store, tl.ns.Name))

	ts.TamperEntry(t, tl.ns.Name, seq, "agent_run", "run-2")

	wantInvalidAt(t, check(t, ts.Store, tl.ns.Name), seq)
}

func testChainStaleFence(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)

	stale := tl.ns.Fence()
	stale.FailoverVersion--

	e := newEntry(tl.ns.Name, "alice", "req-start", tl.tick())
	e.Action = audit.ActionStartChain

	if _, err := ts.Store.StartChain(t.Context(), stale, e); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("start with a stale fence: got %v, want ErrFenced", err)
	}
}

func testChainRecordRoundTrip(t *testing.T, ts ChainTestStore) {
	t.Helper()

	s := ts.Store
	at := now().Truncate(time.Millisecond)

	for _, want := range []audit.ChainRecord{
		{
			ChangedAt: at, ChangedBy: "alice", State: audit.ChainStateOff, Pending: false,
			EnteredMaintenance: false, MigratingAt: time.Time{}, LogReplaced: false,
		},
		{
			ChangedAt: at.Add(time.Second), ChangedBy: "bob", State: audit.ChainStateOn, Pending: true,
			EnteredMaintenance: true, MigratingAt: at.Add(time.Second), LogReplaced: false,
		},
		{
			ChangedAt: at.Add(2 * time.Second), ChangedBy: "bob", State: audit.ChainStateOn, Pending: false,
			EnteredMaintenance: true, MigratingAt: time.Time{}, LogReplaced: true,
		},
		{
			ChangedAt: at.Add(3 * time.Second), ChangedBy: "bob", State: audit.ChainStateOn, Pending: false,
			EnteredMaintenance: false, MigratingAt: time.Time{}, LogReplaced: true,
		},
	} {
		if err := StoreRecord(t.Context(), s, want); err != nil {
			t.Fatalf("save chain record %+v: %v", want, err)
		}

		got, err := s.ChainRecord(t.Context())
		if err != nil {
			t.Fatalf("chain record: %v", err)
		}

		if !got.ChangedAt.Equal(want.ChangedAt) || got.ChangedBy != want.ChangedBy || got.State != want.State ||
			got.Pending != want.Pending || got.EnteredMaintenance != want.EnteredMaintenance ||
			!got.MigratingAt.Equal(want.MigratingAt) || got.LogReplaced != want.LogReplaced {
			t.Fatalf("chain record: got %+v, want %+v", got, want)
		}
	}
}

func testChainCheckEach(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(2)
	strip(t, ts, tl.ns.Name, 2)

	scopes := []namespace.Name{audit.ServerScope, tl.ns.Name}

	got, err := ts.Store.CheckEach(t.Context(), scopes)
	if err != nil {
		t.Fatalf("check each: %v", err)
	}

	if len(got) != len(scopes) {
		t.Fatalf("check each: got %d results, want %d", len(got), len(scopes))
	}

	for i, scope := range scopes {
		if want := check(t, ts.Store, scope); got[i] != want {
			t.Fatalf("check each %s: got %+v, want %+v", scope, got[i], want)
		}
	}
}

// Workers and appends of each worker of testChainConcurrentAppends.
const (
	concurrentWorkers = 8
	concurrentAppends = 25
)

func testChainConcurrentAppends(t *testing.T, ts ChainTestStore) {
	t.Helper()

	s := ts.Store
	tl := newTimeline(t, s)
	base := tl.tick()

	// Each request takes its time before its transaction, so the times
	// arrive out of the order of the commits. Six workers append to acme
	// and two to the server scope.
	var wg sync.WaitGroup

	for w := range concurrentWorkers {
		wg.Go(func() {
			for i := range concurrentAppends {
				at := base.Add(time.Duration((i*37+w*101)%500) * time.Millisecond)
				if err := concurrentAppend(t, s, tl.ns, w, at); err != nil {
					t.Errorf("worker %d append %d: %v", w, i, err)

					return
				}
			}
		})
	}

	wg.Wait()

	for _, scope := range []namespace.Name{tl.ns.Name, audit.ServerScope} {
		wantValid(t, check(t, s, scope))
	}
}

// concurrentAppend appends one entry with the time at for worker w: to the
// server scope for the last two workers, else to ns.
func concurrentAppend(t *testing.T, s ChainStore, ns namespace.Namespace, w int, at time.Time) error {
	t.Helper()

	if w < concurrentWorkers-2 {
		_, err := s.Append(t.Context(), ns.Fence(), newEntry(ns.Name, "admin", "req-"+strconv.Itoa(w), at))

		return err
	}

	e := newEntry(audit.ServerScope, "admin", "req-"+strconv.Itoa(w), at)
	e.Action, e.Object = "server:update-settings", audit.ServerScope.String()

	_, err := s.AppendServer(t.Context(), e)

	return err
}

// testChainAppendAfterEndTwo checks two appends after an end entry while
// the stored state is still on.
func testChainAppendAfterEndTwo(t *testing.T, ts ChainTestStore) {
	t.Helper()

	testChainAppendAfterEnd(t, ts, 2)
}

// testChainAppendAfterEndThree checks three appends after an end entry
// while the stored state is still on.
func testChainAppendAfterEndThree(t *testing.T, ts ChainTestStore) {
	t.Helper()

	testChainAppendAfterEnd(t, ts, 3)
}

// testChainAppendAfterEnd appends n entries after an end entry while the
// stored state is still on: none holds a hash. Storing off then checks as
// valid.
func testChainAppendAfterEnd(t *testing.T, ts ChainTestStore, n int) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.append(1)

	end := newEntry(tl.ns.Name, "alice", "req-end", tl.tick())
	end.Action = audit.ActionEndChain

	wrote, err := ts.Store.EndChain(t.Context(), tl.ns.Fence(), end)
	if err != nil || !wrote {
		t.Fatalf("end chain: wrote %v, %v; want one entry", wrote, err)
	}

	later := tl.append(n)
	for i := range later {
		if later[i].Hash != "" || later[i].PrevHash != "" {
			t.Fatalf("append %d after the end entry with the state still on: got %+v, want no hash", i, later[i])
		}
	}

	rec := audit.ChainRecord{
		ChangedAt: tl.tick(), ChangedBy: "alice", State: audit.ChainStateOff, Pending: false,
		EnteredMaintenance: false, MigratingAt: time.Time{}, LogReplaced: false,
	}
	if err := StoreRecord(t.Context(), ts.Store, rec); err != nil {
		t.Fatalf("save chain record: %v", err)
	}

	wantValid(t, check(t, ts.Store, tl.ns.Name))
}

func testChainAppendAfterStateBeforeStart(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.migrate(audit.ChainStateOff)
	tl.append(1)

	turning := audit.ChainRecord{
		ChangedAt: tl.tick(), ChangedBy: "alice", State: audit.ChainStateOn, Pending: true,
		EnteredMaintenance: false, MigratingAt: time.Time{}, LogReplaced: false,
	}
	if err := StoreRecord(t.Context(), ts.Store, turning); err != nil {
		t.Fatalf("save chain record: %v", err)
	}

	// The scope acme ends with an entry without a hash. An append after the
	// stored state turns on, and before the start entry, holds no hash; the
	// start entry still follows, with a digest that covers it.
	waiting := tl.append(1)[0]
	if waiting.Hash != "" || waiting.PrevHash != "" {
		t.Fatalf("append after the stored state with no start entry yet: got %+v, want no hash", waiting)
	}

	start := newEntry(tl.ns.Name, "alice", "req-start", tl.tick())
	start.Action = audit.ActionStartChain

	wrote, err := ts.Store.StartChain(t.Context(), tl.ns.Fence(), start)
	if err != nil || !wrote {
		t.Fatalf("start chain: wrote %v, %v; want one entry", wrote, err)
	}

	done := audit.ChainRecord{
		ChangedAt: tl.tick(), ChangedBy: "alice", State: audit.ChainStateOn, Pending: false,
		EnteredMaintenance: false, MigratingAt: time.Time{}, LogReplaced: false,
	}
	if err := StoreRecord(t.Context(), ts.Store, done); err != nil {
		t.Fatalf("save chain record: %v", err)
	}

	wantValid(t, check(t, ts.Store, tl.ns.Name))
}

func testChainAppendAfterFailedMigration(t *testing.T, ts ChainTestStore) {
	t.Helper()

	tl := newTimeline(t, ts.Store)
	tl.migrate(audit.ChainStateOff)
	tl.append(1)

	// The migration to on stores the state first, then writes the start
	// entries. It stops after the store here, so no start entry follows.
	turning := audit.ChainRecord{
		ChangedAt: tl.tick(), ChangedBy: "alice", State: audit.ChainStateOn, Pending: true,
		EnteredMaintenance: false, MigratingAt: time.Time{}, LogReplaced: false,
	}
	if err := StoreRecord(t.Context(), ts.Store, turning); err != nil {
		t.Fatalf("save chain record: %v", err)
	}

	waiting := tl.append(1)[0]
	if waiting.Hash != "" || waiting.PrevHash != "" {
		t.Fatalf("append after a failed migration to on: got %+v, want no hash", waiting)
	}

	agrees, err := audit.LogAgrees(t.Context(), ts.Store, []namespace.Name{tl.ns.Name}, audit.ChainStateOn)
	if err != nil {
		t.Fatalf("log agrees: %v", err)
	}

	if agrees {
		t.Fatal("log after a failed migration to on agrees with on, want no agreement")
	}

	start := newEntry(tl.ns.Name, "alice", "req-start", tl.tick())
	start.Action = audit.ActionStartChain

	wrote, err := ts.Store.StartChain(t.Context(), tl.ns.Fence(), start)
	if err != nil || !wrote {
		t.Fatalf("start chain: wrote %v, %v; want one entry", wrote, err)
	}

	done := audit.ChainRecord{
		ChangedAt: tl.tick(), ChangedBy: "alice", State: audit.ChainStateOn, Pending: false,
		EnteredMaintenance: false, MigratingAt: time.Time{}, LogReplaced: false,
	}
	if err := StoreRecord(t.Context(), ts.Store, done); err != nil {
		t.Fatalf("save chain record: %v", err)
	}

	wantValid(t, check(t, ts.Store, tl.ns.Name))
}

func testChainSecondHandle(t *testing.T, ts ChainTestStore) {
	t.Helper()

	if ts.Reopen == nil {
		t.Skip("the adapter allows one handle per database, so no fresh handle can read the chain state")
	}

	tl := newTimeline(t, ts.Store)
	tl.append(1)

	other := ts.Reopen(t)

	tl.migrate(audit.ChainStateOff)

	off := newEntry(tl.ns.Name, "admin", "req-h2-off", tl.tick())

	storedOff, err := other.Append(t.Context(), tl.ns.Fence(), off)
	if err != nil {
		t.Fatalf("append through a second handle while off: %v", err)
	}

	if storedOff.Hash != "" {
		t.Fatalf("append through a second handle while off: hash %q, want none", storedOff.Hash)
	}

	tl.migrate(audit.ChainStateOn)

	on := newEntry(tl.ns.Name, "admin", "req-h2-on", tl.tick())

	storedOn, err := other.Append(t.Context(), tl.ns.Fence(), on)
	if err != nil {
		t.Fatalf("append through a second handle while on: %v", err)
	}

	if storedOn.Hash == "" {
		t.Fatal("append through a second handle while on: no hash, want a hash")
	}

	wantValid(t, check(t, ts.Store, tl.ns.Name))
}

// approvalKind names the durable operation of a chain approval.
const approvalKind = durable.Kind("audit-chain-migration")

// approvalKey is the fixed start key of a chain approval.
const approvalKey = "audit-chain-migration"

// approvalVersion is the version of the migration operation.
const approvalVersion = 1

// approvalRetryKey is the start key of a retry after an ended operation.
const approvalRetryKey = "audit-chain-migration-retry"

// approvalPorts answers the approval, break and durable ports of s. It fails
// the test when the store misses one: every adapter runs the approval cases.
//
//nolint:ireturn // The approval cases need the three test ports together.
func approvalPorts(t *testing.T, s ChainStore) (ChainApprover, ChainBreaker, durable.Store) {
	t.Helper()

	approver, ok := s.(ChainApprover)
	if !ok {
		t.Fatal("the store does not approve chain changes")
	}

	breaker, ok := s.(ChainBreaker)
	if !ok {
		t.Fatal("the store does not break audit appends")
	}

	holder, ok := s.(ChainOperations)
	if !ok {
		t.Fatal("the store keeps no durable operations")
	}

	return approver, breaker, holder.DurableOperationsPort()
}

// waitingChange returns the last change that the record of saveApprovalWait holds.
func waitingChange() audit.ChainChange {
	return audit.ChainChange{At: now(), By: "", To: audit.ChainStateOn}
}

// saveApprovalWait stores a waiting change to off.
func saveApprovalWait(t *testing.T, s ChainStore) {
	t.Helper()

	err := StoreRecord(t.Context(), s, audit.ChainRecord{
		ChangedAt: waitingChange().At, ChangedBy: "", State: audit.ChainStateOn, Pending: true,
		EnteredMaintenance: false, MigratingAt: time.Time{}, LogReplaced: false,
	})
	if err != nil {
		t.Fatalf("save chain record: %v", err)
	}
}

// approvalCaller answers the caller entry of the approval cases.
func approvalCaller() audit.Entry {
	return audit.Entry{
		At: now(), Namespace: audit.ServerScope, Subject: "alice", IDPSubject: "", TokenID: "tok-1",
		Action: audit.ActionSetChain, Object: audit.ServerScope.String(), ObjectID: "",
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1",
		UserAgent: "test", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "req-1", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// approvalFixed answers the start request of change under the fixed key.
func approvalFixed(t *testing.T, change audit.ChainChange) durable.StartRequest {
	t.Helper()

	input, err := json.Marshal(change)
	if err != nil {
		t.Fatalf("encode change: %v", err)
	}

	return durable.StartRequest{Key: approvalKey, Kind: approvalKind, Version: approvalVersion, Input: input}
}

// approvalEntryCount answers the count of approval entries in the server
// scope: entries with the action that records an approved chain change.
func approvalEntryCount(t *testing.T, s ChainStore) int {
	t.Helper()

	listing, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list server scope: %v", err)
	}

	var count int

	for i := range listing.Entries {
		if listing.Entries[i].Action == audit.ActionSetChain {
			count++
		}
	}

	return count
}

// approvalOperationCount answers the count of migration operations.
func approvalOperationCount(t *testing.T, ops durable.Store) int {
	t.Helper()

	found, err := ops.List(t.Context(), durable.Filter{Kind: approvalKind, States: nil, Limit: 0})
	if err != nil {
		t.Fatalf("list migration operations: %v", err)
	}

	return len(found)
}

// testChainApproveOne proves that one approval of a waiting change writes one
// approval entry and starts one operation.
func testChainApproveOne(t *testing.T, ts ChainTestStore) {
	t.Helper()

	approver, _, ops := approvalPorts(t, ts.Store)
	saveApprovalWait(t, ts.Store)

	change := audit.ChainChange{At: now(), By: "alice", To: audit.ChainStateOff}
	entry := audit.ChainSetEntry(approvalCaller(), change)
	fixed := approvalFixed(t, change)

	_, err := approver.ApproveChainChange(t.Context(), entry, waitingChange(), fixed, approvalRetryKey)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}

	if got := approvalEntryCount(t, ts.Store); got != 1 {
		t.Fatalf("approval entries = %d, want 1", got)
	}

	if got := approvalOperationCount(t, ops); got != 1 {
		t.Fatalf("migration operations = %d, want 1", got)
	}
}

// testChainApproveConflictingKey proves that an approval whose fixed key names
// an operation of another kind writes no entry and starts no operation.
func testChainApproveConflictingKey(t *testing.T, ts ChainTestStore) {
	t.Helper()

	approver, _, ops := approvalPorts(t, ts.Store)
	saveApprovalWait(t, ts.Store)

	conflict := durable.StartRequest{Key: approvalKey, Kind: "other-kind", Version: 1, Input: nil}

	_, _, err := ops.Start(t.Context(), conflict)
	if err != nil {
		t.Fatalf("start conflicting operation: %v", err)
	}

	change := audit.ChainChange{At: now(), By: "alice", To: audit.ChainStateOff}
	entry := audit.ChainSetEntry(approvalCaller(), change)
	fixed := approvalFixed(t, change)

	_, err = approver.ApproveChainChange(t.Context(), entry, waitingChange(), fixed, approvalRetryKey)
	if !errors.Is(err, durable.ErrKeyConflict) {
		t.Fatalf("approve with a conflicting start key: %v, want ErrKeyConflict", err)
	}

	if got := approvalEntryCount(t, ts.Store); got != 0 {
		t.Fatalf("approval entries after a failed start = %d, want none", got)
	}

	if got := approvalOperationCount(t, ops); got != 0 {
		t.Fatalf("migration operations after a failed start = %d, want none", got)
	}
}

// testChainApproveNoChange proves that an approval with no waiting change
// answers the sentinel error and writes nothing.
func testChainApproveNoChange(t *testing.T, ts ChainTestStore) {
	t.Helper()

	approver, _, ops := approvalPorts(t, ts.Store)

	change := audit.ChainChange{At: now(), By: "alice", To: audit.ChainStateOff}
	entry := audit.ChainSetEntry(approvalCaller(), change)
	fixed := approvalFixed(t, change)

	_, err := approver.ApproveChainChange(t.Context(), entry, waitingChange(), fixed, approvalRetryKey)
	if !errors.Is(err, audit.ErrNoChainChange) {
		t.Fatalf("approve with nothing waiting: %v, want ErrNoChainChange", err)
	}

	if got := approvalEntryCount(t, ts.Store); got != 0 {
		t.Fatalf("approval entries with nothing waiting = %d, want none", got)
	}

	if got := approvalOperationCount(t, ops); got != 0 {
		t.Fatalf("migration operations with nothing waiting = %d, want none", got)
	}
}

// testChainApproveRollback proves that when the durable start succeeds but
// the audit append fails, neither the entry nor the operation exists: the
// transaction rolled back.
func testChainApproveRollback(t *testing.T, ts ChainTestStore) {
	t.Helper()

	approver, breaker, ops := approvalPorts(t, ts.Store)
	saveApprovalWait(t, ts.Store)

	if err := breaker.BreakAuditAppends(t.Context()); err != nil {
		t.Fatalf("break audit appends: %v", err)
	}

	change := audit.ChainChange{At: now(), By: "alice", To: audit.ChainStateOff}
	entry := audit.ChainSetEntry(approvalCaller(), change)
	fixed := approvalFixed(t, change)

	_, err := approver.ApproveChainChange(t.Context(), entry, waitingChange(), fixed, approvalRetryKey)
	if err == nil {
		t.Fatal("approve with a broken audit append succeeded, want an error")
	}

	if got := approvalEntryCount(t, ts.Store); got != 0 {
		t.Fatalf("approval entries after a broken append = %d, want none", got)
	}

	if got := approvalOperationCount(t, ops); got != 0 {
		t.Fatalf("migration operations after a broken append = %d, want none", got)
	}
}
