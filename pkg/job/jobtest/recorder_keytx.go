//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package jobtest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
)

// emptySHA256 is the SHA-256 of no content.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// keyTxCases returns the cases of the item key record in the transaction of
// the item.
func keyTxCases() []recorderCase {
	return []recorderCase{
		{"keys: the record of a plan key commits with the reserved plan", testKeyCommitsWithPlan},
		{"keys: a late key of a plan leaves no key record and no plan", testLatePlanKey},
		{"keys: a shredded stored key of a plan answers ErrShredded and leaves no plan", testShreddedPlanKey},
		{"keys: a plan whose key record is stored keeps the stored record", testStoredPlanKey},
		{"keys: the record of a log key commits with the log version", testKeyCommitsWithLog},
		{"keys: a late key of chunk 0 leaves no key record and no log version", testLateLogKey},
		{"keys: a shredded stored key of a log answers ErrShredded and leaves no log version", testShreddedLogKey},
		{"keys: a log version whose key record is stored keeps the stored record", testStoredLogKey},
		{"keys: a plan with no key or the key of another item is ErrInvalid", testKeyRefusals},
		{"keys: a log version with no key or the key of another item is ErrInvalid", testLogKeyRefusals},
		{"keys: a slow blob store does not hold the namespace of a new plan", testSlowBlobsPlan},
		{"keys: a slow blob store does not hold the namespace of a new log", testSlowBlobsLog},
		{"keys: a failed key blob write reserves no plan", testFailedKeyBlobPlan},
		{"keys: a failed key blob write reserves no log version", testFailedKeyBlobLog},
		{"keys: a plan reserve that another call won deletes its key blob", testLostPlanReserve},
		{"keys: a log reserve that another call won deletes its key blob", testLostLogReserve},
		{"keys: an unknown answer of a reserve keeps the key blob", testUnknownReserve},
		{"keys: a repeat of a plan reserve and a refused reserve write no key blob", testNoKeyBlobForNothing},
		{"keys: a write with a stale fence writes no key blob and the store refuses it", testStaleFenceKeyBlob},
		{"keys: a write of an ended claim writes no key blob and the store refuses it", testEndedClaimKeyBlob},
	}
}

// newPlanFor returns a reserve of a new plan of the job of a, with a prepared
// key that names no blob.
func newPlanFor(t *testing.T, h RecorderHarness, a *job.Assignment) *job.NewPlan {
	t.Helper()

	j := jobOf(t, h.Harness, a.Claim.Job)
	id := job.PlanIDPrefix + "keytx"
	now := time.Now().UTC()

	return &job.NewPlan{
		Plan: job.PlanRef{
			ID: id, ItemKey: "", StateVersion: "", Parts: nil, CreatedAt: now,
			ExpiresAt: history.ExpiresAt(now, h.Retention.Plan), RedactedAt: time.Time{},
		},
		Key: secrettest.PreparedKey(t, itemKeyOf(t, &j, secret.ItemKindPlan, id)),
	}
}

// newLogFor returns the new log version that chunk 0 of the step creates, with a
// prepared key that names no blob.
func newLogFor(t *testing.T, h RecorderHarness, a *job.Assignment) *job.NewLog {
	t.Helper()

	j := jobOf(t, h.Harness, a.Claim.Job)
	id := job.LogVersionIDPrefix + "keytx"
	now := time.Now().UTC()

	return &job.NewLog{
		Log: job.LogRef{
			ID: id, ItemKey: "", Version: 1, Chunks: 0, SHA256: "", Size: 0, CreatedAt: now,
			ClosedAt: time.Time{}, ExpiresAt: history.ExpiresAt(now, h.Retention.JobLog), RedactedAt: time.Time{},
			ReplacedBy: "", Matches: 0,
			Replaces: "",
		},
		Key: secrettest.PreparedKey(t, itemKeyOf(t, &j, secret.ItemKindJobLog, id)),
	}
}

func testKeyCommitsWithPlan(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	np := newPlanFor(t, h, a)

	p, err := h.Records.ReservePlan(t.Context(), a.Claim, np)
	if err != nil {
		t.Fatalf("ReservePlan = %v", err)
	}

	k, err := h.ItemKeys.GetItemKey(t.Context(), np.Key.Ref())
	if err != nil || k.ID != p.ItemKey || p.ItemKey == "" {
		t.Fatalf("record = %+v, %v; want the record that the plan names (%q)", k, err, p.ItemKey)
	}

	if _, readErr := h.Records.Plan(t.Context(), f.fence.Namespace, p.ID); !errors.Is(readErr, job.ErrNotFound) {
		t.Errorf("Plan of a reserve = %v, want ErrNotFound: it has no part", readErr)
	}
}

// lateKey returns the key of ref whose attempt deadline passed.
func lateKey(t *testing.T, ref secret.ItemRef) secret.PreparedItemKey {
	t.Helper()

	return secrettest.PreparedKeyFor(t, ref, -time.Second)
}

// wantNoPlanRow checks that neither the plan of np nor its key record is
// stored, and that the phase still takes a plan.
func wantNoPlanRow(t *testing.T, h RecorderHarness, a *job.Assignment, np *job.NewPlan) {
	t.Helper()

	if _, err := h.Records.Plan(t.Context(), a.Claim.Fence.Namespace, np.Plan.ID); !errors.Is(err, job.ErrNotFound) {
		t.Errorf("Plan after the failed reserve = %v, want ErrNotFound", err)
	}

	// The failure leaves the phase as it was: a plan still stores.
	putPlan(t, h, a)
}

// testLatePlanKey sends a key whose deadline passed. The blob of such a key can
// be gone, so the store commits nothing.
func testLatePlanKey(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	np := newPlanFor(t, h, a)
	np.Key = lateKey(t, np.Key.Ref())

	if _, err := h.Records.ReservePlan(t.Context(), a.Claim, np); !errors.Is(err, secret.ErrItemKeyAttemptExpired) {
		t.Fatalf("ReservePlan with a late key = %v, want ErrItemKeyAttemptExpired", err)
	}

	if k, err := h.ItemKeys.GetItemKey(t.Context(), np.Key.Ref()); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Errorf("record after the failed reserve = %+v, %v; want ErrKeyNotFound", k, err)
	}

	wantNoPlanRow(t, h, a, np)
}

// seedKey stores a record for ref before its item exists.
func seedKey(t *testing.T, h RecorderHarness, ref secret.ItemRef, fence namespace.Fence) secret.ItemKey {
	t.Helper()

	k, err := h.ItemKeys.SeedItemKey(t.Context(), secrettest.PreparedKey(t, ref), fence)
	if err != nil {
		t.Fatalf("SeedItemKey = %v", err)
	}

	return k
}

func testShreddedPlanKey(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	np := newPlanFor(t, h, a)
	first := seedKey(t, h, np.Key.Ref(), f.fence)

	if _, err := h.ItemKeys.ShredItemKey(t.Context(), first.Ref, time.Now(), f.fence); err != nil {
		t.Fatalf("ShredItemKey = %v", err)
	}

	if _, err := h.Records.ReservePlan(t.Context(), a.Claim, np); !errors.Is(err, secret.ErrShredded) {
		t.Fatalf("ReservePlan with a shredded stored key = %v, want ErrShredded", err)
	}

	wantNoPlanRow(t, h, a, np)
}

func testStoredPlanKey(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	np := newPlanFor(t, h, a)
	first := seedKey(t, h, np.Key.Ref(), f.fence)

	p, err := h.Records.ReservePlan(t.Context(), a.Claim, np)
	if err != nil || p.ItemKey != first.ID {
		t.Fatalf("ReservePlan = %+v, %v; want the stored record %s", p, err, first.ID)
	}
}

func testKeyCommitsWithLog(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openApply(t, h, f, "unit-0")
	mustBegin(t, h, a, stepPrepare)

	nl := newLogFor(t, h, a)
	reserve := job.ChunkReserve{Seq: 0, SHA256: emptySHA256, Size: 0, Caps: nil, Newest: time.Time{}}

	plan, err := h.Records.ReserveLogChunk(t.Context(), a.Claim, stepPrepare, reserve, nl)
	if err != nil || plan.Version != nl.Log.ID {
		t.Fatalf("ReserveLogChunk = %+v, %v; want the new version", plan, err)
	}

	rec, err := h.Records.Log(t.Context(), f.fence.Namespace, nl.Log.ID)
	if err != nil {
		t.Fatalf("Log = %v", err)
	}

	k, err := h.ItemKeys.GetItemKey(t.Context(), nl.Key.Ref())
	if err != nil || k.ID != rec.Log.ItemKey || k.ID == "" {
		t.Fatalf("record = %+v, %v; want the record that the log version names (%q)", k, err, rec.Log.ItemKey)
	}
}

func testLateLogKey(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openApply(t, h, f, "unit-0")
	mustBegin(t, h, a, stepPrepare)

	nl := newLogFor(t, h, a)
	nl.Key = lateKey(t, nl.Key.Ref())
	reserve := job.ChunkReserve{Seq: 0, SHA256: emptySHA256, Size: 0, Caps: nil, Newest: time.Time{}}

	_, err := h.Records.ReserveLogChunk(t.Context(), a.Claim, stepPrepare, reserve, nl)
	if !errors.Is(err, secret.ErrItemKeyAttemptExpired) {
		t.Fatalf("ReserveLogChunk with a late key = %v, want ErrItemKeyAttemptExpired", err)
	}

	if k, err := h.ItemKeys.GetItemKey(t.Context(), nl.Key.Ref()); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Errorf("record after the failed reserve = %+v, %v; want ErrKeyNotFound", k, err)
	}

	if _, err := h.Records.Log(t.Context(), f.fence.Namespace, nl.Log.ID); !errors.Is(err, job.ErrNotFound) {
		t.Errorf("Log after the failed reserve = %v, want ErrNotFound", err)
	}

	// The step has no log version, so the recorder still creates one.
	mustAppend(t, h, a, 0, "after the failure\n")
}

// reserveLog sends nl straight to the store as chunk 0 of the step of a.
func reserveLog(t *testing.T, h RecorderHarness, a *job.Assignment, nl *job.NewLog) error {
	t.Helper()

	_, err := h.Records.ReserveLogChunk(t.Context(), a.Claim, stepPrepare,
		job.ChunkReserve{Seq: 0, SHA256: emptySHA256, Size: 0, Caps: nil, Newest: time.Time{}}, nl)

	return err
}

func testShreddedLogKey(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openApply(t, h, f, "unit-0")
	mustBegin(t, h, a, stepPrepare)

	nl := newLogFor(t, h, a)
	first := seedKey(t, h, nl.Key.Ref(), f.fence)

	if _, err := h.ItemKeys.ShredItemKey(t.Context(), first.Ref, time.Now(), f.fence); err != nil {
		t.Fatalf("ShredItemKey = %v", err)
	}

	if err := reserveLog(t, h, a, nl); !errors.Is(err, secret.ErrShredded) {
		t.Fatalf("ReserveLogChunk with a shredded stored key = %v, want ErrShredded", err)
	}

	if _, err := h.Records.Log(t.Context(), f.fence.Namespace, nl.Log.ID); !errors.Is(err, job.ErrNotFound) {
		t.Errorf("Log after the failed reserve = %v, want ErrNotFound", err)
	}

	// The step has no log version, so the recorder still creates one.
	mustAppend(t, h, a, 0, "after the failure\n")
}

func testStoredLogKey(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openApply(t, h, f, "unit-0")
	mustBegin(t, h, a, stepPrepare)

	nl := newLogFor(t, h, a)
	first := seedKey(t, h, nl.Key.Ref(), f.fence)

	if err := reserveLog(t, h, a, nl); err != nil {
		t.Fatalf("ReserveLogChunk = %v", err)
	}

	rec, err := h.Records.Log(t.Context(), f.fence.Namespace, nl.Log.ID)
	if err != nil || rec.Log.ItemKey != first.ID {
		t.Fatalf("Log = %+v, %v; want the stored record %s", rec.Log, err, first.ID)
	}

	if k, err := h.ItemKeys.GetItemKey(t.Context(), nl.Key.Ref()); err != nil || k.ID != first.ID {
		t.Errorf("record after the reserve = %+v, %v; want the first record %s", k, err, first.ID)
	}
}

// testKeyRefusals checks the layer of the store: whatever the caller of the
// store passes, the record of a key never lands for another item than the one
// that commits with it.
func testKeyRefusals(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	j := jobOf(t, h.Harness, a.Claim.Job)

	for name, key := range hostileKeys(t, &j, secret.ItemKindPlan, secret.ItemKindJobLog, job.PlanIDPrefix+"keytx") {
		np := newPlanFor(t, h, a)
		np.Key = *key

		if _, err := h.Records.ReservePlan(t.Context(), a.Claim, np); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("ReservePlan with %s = %v, want ErrInvalid", name, err)
		}

		if k, err := h.ItemKeys.GetItemKey(t.Context(), key.Ref()); err == nil {
			t.Errorf("record after ReservePlan with %s = %+v, want none", name, k)
		}
	}
}

// testLogKeyRefusals is testKeyRefusals for the log version of chunk 0.
func testLogKeyRefusals(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openApply(t, h, f, "unit-0")
	mustBegin(t, h, a, stepPrepare)

	j := jobOf(t, h.Harness, a.Claim.Job)
	reserve := job.ChunkReserve{Seq: 0, SHA256: emptySHA256, Size: 0, Caps: nil, Newest: time.Time{}}

	for name, key := range hostileKeys(t, &j, secret.ItemKindJobLog, secret.ItemKindPlan, job.LogVersionIDPrefix+"keytx") {
		nl := newLogFor(t, h, a)
		nl.Key = *key

		_, err := h.Records.ReserveLogChunk(t.Context(), a.Claim, stepPrepare, reserve, nl)
		if !errors.Is(err, job.ErrInvalid) {
			t.Errorf("ReserveLogChunk with %s = %v, want ErrInvalid", name, err)
		}

		if k, err := h.ItemKeys.GetItemKey(t.Context(), key.Ref()); err == nil {
			t.Errorf("record after ReserveLogChunk with %s = %+v, want none", name, k)
		}
	}
}

// hostileKeys returns the zero key, and valid keys that are not the key of the
// item id of j. The first kind is the kind of that item, other is another kind.
func hostileKeys(
	t *testing.T, j *job.Job, kind, other secret.ItemKind, id string,
) map[string]*secret.PreparedItemKey {
	t.Helper()

	var zero secret.PreparedItemKey

	otherUnit := itemKeyOf(t, j, kind, id)
	otherUnit.Scope.ID = "another-unit"
	otherNamespace := itemKeyOf(t, j, kind, id)
	otherNamespace.Scope.Namespace = "another"

	return map[string]*secret.PreparedItemKey{
		"the zero key":                 &zero,
		"the key of another item":      new(secrettest.PreparedKey(t, itemKeyOf(t, j, kind, id+"-2"))),
		"the key of another kind":      new(secrettest.PreparedKey(t, itemKeyOf(t, j, other, id))),
		"the key of another unit":      new(secrettest.PreparedKey(t, otherUnit)),
		"the key of another namespace": new(secrettest.PreparedKey(t, otherNamespace)),
	}
}

// recorderOver returns the recorder of h over records, with a sealer that writes
// its key blobs to blobs, under a key-encryption key of its own.
func recorderOver(t *testing.T, h RecorderHarness, records job.RecordStore, blobs blob.Store) *job.DurableRecorder {
	t.Helper()

	wrapper, err := secret.NewBuiltinWrapper(bytes.Repeat([]byte{7}, keyBytes))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	keyBlobs, err := secret.NewItemKeyBlobs(blobs, noRefusals{}, noRefusals{})
	if err != nil {
		t.Fatalf("item key blobs: %v", err)
	}

	sealer, err := secret.NewItemKeySealer(secret.ItemSealerConfig{
		Index: h.ItemKeys, Blobs: keyBlobs, Wrapper: wrapper, Namespaces: h.Namespaces, Now: time.Now,
	})
	if err != nil {
		t.Fatalf("item sealer: %v", err)
	}

	artifacts, err := job.NewArtifactBlobs(h.Blobs, noRefusals{})
	if err != nil {
		t.Fatalf("artifact blobs: %v", err)
	}

	rec, err := job.NewRecorder(job.RecorderConfig{
		Store: records, Jobs: h.Jobs, Blobs: artifacts, Sealer: sealer, Namespaces: h.Namespaces,
		Retention: h.Retention, ApplyGate: allowApplyGate{}, DenialAudit: dropDenials{}, Now: time.Now,
		Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}

	return rec
}

// otherWrite is a fenced write of the namespace of the job j that no recorder
// makes.
func otherWrite(t *testing.T, h RecorderHarness, j *job.Job, fence namespace.Fence) func(context.Context) error {
	t.Helper()

	k := secrettest.PreparedKey(t, itemKeyOf(t, j, secret.ItemKindPlan, job.PlanIDPrefix+"other-write"))

	return func(ctx context.Context) error {
		_, err := h.ItemKeys.SeedItemKey(ctx, k, fence)

		return err
	}
}

func testSlowBlobsPlan(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	j := jobOf(t, h.Harness, a.Claim.Job)

	secrettest.DuringSlowBlobWrite(t, h.Blobs, func(ctx context.Context, slow blob.Store) error {
		_, err := recorderOver(t, h, h.Records, slow).BeginPlan(ctx, a.Claim)

		return err
	}, otherWrite(t, h, &j, f.fence))
}

func testSlowBlobsLog(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openApply(t, h, f, "unit-0")
	mustBegin(t, h, a, stepPrepare)

	j := jobOf(t, h.Harness, a.Claim.Job)

	secrettest.DuringSlowBlobWrite(t, h.Blobs, func(ctx context.Context, slow blob.Store) error {
		return recorderOver(t, h, h.Records, slow).AppendLog(
			ctx, a.Claim, stepPrepare, 0, strings.NewReader("line\n"),
		)
	}, otherWrite(t, h, &j, f.fence))
}

// countingPuts counts the writes to a blob store.
type countingPuts struct {
	blob.Store

	puts atomic.Int64
}

func (c *countingPuts) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	c.puts.Add(1)

	return c.Store.Put(ctx, key, r)
}

// testNoKeyBlobForNothing counts the key blobs of the recorder: one for the first
// reserve of a plan, none for a repeat, and none for a phase that the job does
// not have, which the recorder refuses first.
func testNoKeyBlobForNothing(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	counted := &countingPuts{Store: h.Blobs, puts: atomic.Int64{}}
	rec := recorderOver(t, h, h.Records, counted)

	bad := a.Claim
	bad.Phase = 99

	if _, err := rec.BeginPlan(t.Context(), bad); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("BeginPlan of a phase that does not exist = %v, want ErrInvalid", err)
	}

	if n := counted.puts.Load(); n != 0 {
		t.Errorf("a refused reserve wrote %d key blobs", n)
	}

	for range 2 {
		if _, err := rec.BeginPlan(t.Context(), a.Claim); err != nil {
			t.Fatalf("BeginPlan = %v", err)
		}
	}

	if n := counted.puts.Load(); n != 1 {
		t.Errorf("two reserves of one plan wrote %d key blobs, want 1", n)
	}
}

// testStaleFenceKeyBlob moves the fence of the namespace after the claim.
func testStaleFenceKeyBlob(t *testing.T, h RecorderHarness) {
	t.Helper()

	staleKeyBlobs(t, h, namespace.ErrFenced, func(t *testing.T, a *job.Assignment) {
		t.Helper()

		if _, err := h.Domain.BumpFence(t.Context(), a.Claim.Fence); err != nil {
			t.Fatalf("BumpFence = %v", err)
		}
	})
}

// testEndedClaimKeyBlob ends the phase of the claim.
func testEndedClaimKeyBlob(t *testing.T, h RecorderHarness) {
	t.Helper()

	staleKeyBlobs(t, h, job.ErrClaimLost, func(t *testing.T, a *job.Assignment) {
		t.Helper()

		err := h.Claimer.Finish(
			t.Context(),
			a.Claim,
			job.Outcome{LeaseLost: false, Succeeded: false, Message: "ended before the write", ResourcesLeft: nil},
		)
		if err != nil {
			t.Fatalf("Finish = %v", err)
		}
	})
}

// staleKeyBlobs makes a claim stale with spoil. Then each write of the recorder that
// prepares a key fails with want and writes no blob. The early check of the recorder
// is no guard, so the case also sends each write directly to the store, which refuses
// it in its transaction and keeps no record of the key.
func staleKeyBlobs(
	t *testing.T, h RecorderHarness, want error, spoil func(t *testing.T, a *job.Assignment),
) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	mustBegin(t, h, a, stepPlan)

	np, nl := newPlanFor(t, h, a), newLogFor(t, h, a)

	spoil(t, a)

	counted := &countingPuts{Store: h.Blobs, puts: atomic.Int64{}}
	rec := recorderOver(t, h, h.Records, counted)

	_, beginErr := rec.BeginPlan(t.Context(), a.Claim)
	_, putErr := rec.PutPlan(t.Context(), a.Claim, planParts("display", "apply"))
	appendErr := rec.AppendLog(t.Context(), a.Claim, stepPlan, 0, strings.NewReader("line\n"))

	_, planErr := h.Records.ReservePlan(t.Context(), a.Claim, np)
	_, logErr := h.Records.ReserveLogChunk(t.Context(), a.Claim, stepPlan,
		job.ChunkReserve{Seq: 0, SHA256: emptySHA256, Size: 0, Caps: nil, Newest: time.Time{}}, nl)

	for name, err := range map[string]error{
		"BeginPlan": beginErr, "PutPlan": putErr, "AppendLog": appendErr,
		"ReservePlan of the store": planErr, "ReserveLogChunk of the store": logErr,
	} {
		if !errors.Is(err, want) {
			t.Errorf("%s of a stale claim = %v, want %v", name, err, want)
		}
	}

	if n := counted.puts.Load(); n != 0 {
		t.Errorf("the stale writes wrote %d key blobs, want none", n)
	}

	for _, ref := range []secret.ItemRef{np.Key.Ref(), nl.Key.Ref()} {
		if k, err := h.ItemKeys.GetItemKey(t.Context(), ref); !errors.Is(err, secret.ErrKeyNotFound) {
			t.Errorf("record of %s after the refused reserve = %+v, %v; want ErrKeyNotFound", ref, k, err)
		}
	}
}

// errKeyBlob is the failure of a blob store that writes no key blob.
var errKeyBlob = errors.New("key blob store down")

// errLostAnswer is the answer of a store that does not know if it committed.
var errLostAnswer = errors.New("the answer was lost")

// failingPuts is a blob store that refuses each write.
type failingPuts struct{ blob.Store }

func (failingPuts) Put(context.Context, blob.Key, io.Reader) error { return errKeyBlob }

// rivalRecords is a record store on which another call wins each reserve: it
// reserves the same item with the key of the rival first. With unknown it only
// answers that error, as a store does whose commit can still be in flight.
type rivalRecords struct {
	job.RecordStore

	t       *testing.T
	unknown error
	calls   int
}

func (s *rivalRecords) ReservePlan(ctx context.Context, c job.PhaseClaim, np *job.NewPlan) (job.PlanRef, error) {
	s.calls++

	if s.unknown != nil {
		return job.PlanRef{}, s.unknown
	}

	// Each reserve of a phase uses the same plan ID.
	rival := *np
	rival.Key = secrettest.PreparedKey(s.t, np.Key.Ref())

	if _, err := s.RecordStore.ReservePlan(ctx, c, &rival); err != nil {
		return job.PlanRef{}, err
	}

	return s.RecordStore.ReservePlan(ctx, c, np)
}

func (s *rivalRecords) ReserveLogChunk(
	ctx context.Context, c job.PhaseClaim, step string, r job.ChunkReserve, nl *job.NewLog,
) (job.ChunkPlan, error) {
	s.calls++

	if s.unknown != nil {
		return job.ChunkPlan{}, s.unknown
	}

	if nl == nil {
		return s.RecordStore.ReserveLogChunk(ctx, c, step, r, nl)
	}

	// Each new log version has an ID of its own.
	rival := *nl
	rival.Log.ID += "r"

	ref := nl.Key.Ref()
	ref.Item = rival.Log.ID
	rival.Key = secrettest.PreparedKey(s.t, ref)

	if _, err := s.RecordStore.ReserveLogChunk(ctx, c, step, r, &rival); err != nil {
		return job.ChunkPlan{}, err
	}

	return s.RecordStore.ReserveLogChunk(ctx, c, step, r, nl)
}

// firstPut keeps the key of the first write to a blob store, which is the item
// key blob of a reserve.
type firstPut struct {
	blob.Store

	key blob.Key
}

func (l *firstPut) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	if l.key == "" {
		l.key = key
	}

	return l.Store.Put(ctx, key, r)
}

// exists reports whether the first written blob is in the store.
func (l *firstPut) exists(t *testing.T) bool {
	t.Helper()

	rc, err := l.Get(t.Context(), l.key)
	if errors.Is(err, blob.ErrNotFound) {
		return false
	}

	if err != nil {
		t.Fatalf("get %s: %v", l.key, err)
	}

	if err = rc.Close(); err != nil {
		t.Errorf("close: %v", err)
	}

	return true
}

// testFailedKeyBlobPlan checks that no record can name a blob that was never
// written: the recorder asks the store for nothing.
func testFailedKeyBlobPlan(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	records := &rivalRecords{RecordStore: h.Records, t: t, unknown: nil, calls: 0}
	rec := recorderOver(t, h, records, failingPuts{Store: h.Blobs})

	if _, err := rec.BeginPlan(t.Context(), a.Claim); !errors.Is(err, errKeyBlob) {
		t.Fatalf("BeginPlan with a failed key blob write = %v, want the failure", err)
	}

	if records.calls != 0 {
		t.Errorf("the recorder reserved %d plans with no key blob", records.calls)
	}

	putPlan(t, h, a)
}

// testFailedKeyBlobLog is testFailedKeyBlobPlan for chunk 0 of a log.
func testFailedKeyBlobLog(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openApply(t, h, f, "unit-0")
	mustBegin(t, h, a, stepPrepare)

	records := &rivalRecords{RecordStore: h.Records, t: t, unknown: nil, calls: 0}
	rec := recorderOver(t, h, records, failingPuts{Store: h.Blobs})

	err := rec.AppendLog(t.Context(), a.Claim, stepPrepare, 0, strings.NewReader("line\n"))
	if !errors.Is(err, errKeyBlob) {
		t.Fatalf("AppendLog with a failed key blob write = %v, want the failure", err)
	}

	if records.calls != 0 {
		t.Errorf("the recorder reserved %d log versions with no key blob", records.calls)
	}

	mustAppend(t, h, a, 0, "after the failure\n")
}

func testLostPlanReserve(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	blobs := &firstPut{Store: h.Blobs, key: ""}
	records := &rivalRecords{RecordStore: h.Records, t: t, unknown: nil, calls: 0}

	if _, err := recorderOver(t, h, records, blobs).BeginPlan(t.Context(), a.Claim); err != nil {
		t.Fatalf("BeginPlan after the rival = %v", err)
	}

	if records.calls != 1 || blobs.exists(t) {
		t.Errorf("after %d reserves, the key blob of the lost reserve exists = %v, want 1 and none",
			records.calls, blobs.exists(t))
	}
}

func testLostLogReserve(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openApply(t, h, f, "unit-0")
	mustBegin(t, h, a, stepPrepare)

	blobs := &firstPut{Store: h.Blobs, key: ""}
	records := &rivalRecords{RecordStore: h.Records, t: t, unknown: nil, calls: 0}

	// The key of the rival has no blob, so the write of the chunk fails after
	// the reserve. Only the key blob counts here.
	err := recorderOver(t, h, records, blobs).AppendLog(
		t.Context(), a.Claim, stepPrepare, 0, strings.NewReader("line\n"),
	)
	if err == nil {
		t.Error("AppendLog with a rival key that has no blob = nil, want an error")
	}

	if records.calls != 1 || blobs.exists(t) {
		t.Errorf("after %d reserves, the key blob of the lost reserve exists = %v, want 1 and none",
			records.calls, blobs.exists(t))
	}
}

// testUnknownReserve loses the answer of a reserve whose record is not visible
// yet. The record can still commit, so the recorder must not delete the blob.
func testUnknownReserve(t *testing.T, h RecorderHarness) {
	t.Helper()

	f := setUp(t, h.Harness)
	a := openPlan(t, h, f, "")
	blobs := &firstPut{Store: h.Blobs, key: ""}
	records := &rivalRecords{RecordStore: h.Records, t: t, unknown: errLostAnswer, calls: 0}

	if _, err := recorderOver(t, h, records, blobs).BeginPlan(t.Context(), a.Claim); err == nil {
		t.Fatal("BeginPlan with a lost answer = nil, want an error")
	}

	if !blobs.exists(t) {
		t.Error("the recorder deleted the key blob of a reserve with a lost answer")
	}
}
