package registrytest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// PublishHeld takes a hold on the files of r and publishes r with it, as the
// service does. The result is the answer of Publish, also when the hold is
// refused: Publish then gets a hold that the store does not have.
func PublishHeld(
	ctx context.Context, s registry.Store, r registry.Release, fence namespace.Fence, e audit.Entry,
) error {
	hold, holdErr := registry.NewBlobHold(r.FileHashes())
	if holdErr == nil {
		holdErr = s.HoldBlobs(ctx, hold, fence)
	}

	if err := s.Publish(ctx, r, hold, fence, e); err != nil {
		return fmt.Errorf("publish after a hold that answered %q: %w", fmt.Sprint(holdErr), err)
	}

	return nil
}

// The durable operation of the cases.
const (
	sweepKind  durable.Kind = "registry.sweep-suite"
	sweepLease              = time.Minute
	// sweepAction is the action of the audit entry of a delete in the suite.
	sweepAction = "registry:sweep-suite"
	stagedToken = "abcdefghij0123456789"
	raceRounds  = 25
	// md5Length is the length of an MD5 hash in hex.
	md5Length = 32
)

type holdCase struct {
	name string
	test func(t *testing.T, h *Harness)
}

// RunBlobHolds runs every case of the suite of registry.BlobHolds.
func RunBlobHolds(t *testing.T, newHarness StoreFactory) {
	t.Helper()

	for _, tc := range []holdCase{
		{"a publish needs a live hold", testPublishNeedsHold},
		{"two publishes of the same files", testTwoPublishes},
		{"a repeat needs no live hold", testRepeatNeedsNoHold},
		{"a delete refuses a named blob", testDeleteRefusesNamed},
		{"a delete refuses a blob that a damaged row names", testDeleteRefusesDamaged},
		{"a delete refuses a blob that a publish holds", testDeleteRefusesHeld},
		{"a live delete keeps a publish back", testDeleteKeepsPublishBack},
		{"a publish and a delete at one time", testPublishDeleteRace},
		{"a delete under a claim that is not live", testDeleteStaleClaim},
		{"a delete under the fence of another namespace", testDeleteOtherNamespace},
		{"a delete with a bad argument", testDeleteInvalid},
		{"a hold with a bad argument", testHoldInvalid},
		{"a staged upload needs no hold", testDeleteStaged},
		{"the unnamed blobs", testUnnamedBlobs},
		{"no hold and no delete in maintenance mode", testHoldsMaintenance},
		{"a delete of any file refuses the whole hold", testHoldIsWhole},
		{"the length of a hold", testHoldLength},
		{"a publish ends its hold", testPublishEndsHold},
		{"a delete refuses a blob that one column names", testDeleteRefusesColumn},
		{"the end of a hold needs the current fence", testEndNeedsFence},
		{"a delete whose entry is not stored", testDeleteEntryRefused},
		{"a change that commits during the wait for the lock", testChangeDuringWait},
		{"the place of the walk", testSweepCursor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			tc.test(t, &h)
		})
	}
}

// claim starts an operation and claims it for sweepLease.
func (h *Harness) claim(t *testing.T) durable.Claim {
	t.Helper()

	_, _, err := h.Operations.Start(t.Context(), durable.StartRequest{
		Key: t.Name(), Kind: sweepKind, Input: nil, Version: 1,
	})
	if err != nil {
		t.Fatalf("start the operation: %v", err)
	}

	return h.take(t, "one")
}

func (h *Harness) take(t *testing.T, owner string) durable.Claim {
	t.Helper()

	op, err := h.Operations.Claim(t.Context(), durable.ClaimRequest{
		MaxVersions: nil, Owner: owner, Kinds: []durable.Kind{sweepKind}, Lease: sweepLease, TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("claim the operation: %v", err)
	}

	return op.Claim
}

// deleteOf returns the delete of the content hash in the namespace ns.
func (h *Harness) deleteOf(t *testing.T, ns namespace.Name, hash string, c durable.Claim) registry.BlobDelete {
	t.Helper()

	id := h.ID(t, ns)

	key, err := registry.BlobKey(id, hash)
	if err != nil {
		t.Fatalf("content key: %v", err)
	}

	sweep, err := registry.ParseSweepKey(id, key)
	if err != nil {
		t.Fatalf("sweep key: %v", err)
	}

	return registry.NewBlobDelete(sweep, c)
}

// deleteEntry returns the audit entry of a delete in ns.
func deleteEntry(ns namespace.Name) audit.Entry {
	e := entry(ns)
	e.Action = sweepAction

	return e
}

// deleteEntries returns the number of the delete entries of ns.
func (h *Harness) deleteEntries(t *testing.T, ns namespace.Name) int {
	t.Helper()

	n := 0

	all := h.Entries(t, ns)
	for i := range all {
		if all[i].Action == sweepAction {
			n++
		}
	}

	return n
}

// expectRefusedDelete sends d and requires want and no audit entry.
func (h *Harness) expectRefusedDelete(t *testing.T, d registry.BlobDelete, f namespace.Fence, want error) {
	t.Helper()

	before := h.deleteEntries(t, f.Namespace)

	if err := h.Store.TakeBlobDelete(t.Context(), d, f, deleteEntry(f.Namespace)); !errors.Is(err, want) {
		t.Fatalf("TakeBlobDelete = %v, want %v", err, want)
	}

	if n := h.deleteEntries(t, f.Namespace); n != before {
		t.Fatalf("a refused delete wrote %d entries", n-before)
	}
}

func (h *Harness) mustTake(t *testing.T, d registry.BlobDelete, f namespace.Fence) {
	t.Helper()

	if err := h.Store.TakeBlobDelete(t.Context(), d, f, deleteEntry(f.Namespace)); err != nil {
		t.Fatalf("TakeBlobDelete: %v", err)
	}
}

func holdOf(t *testing.T, hashes ...string) registry.BlobHold {
	t.Helper()

	hold, err := registry.NewBlobHold(hashes)
	if err != nil {
		t.Fatalf("NewBlobHold: %v", err)
	}

	return hold
}

func (h *Harness) mustHold(t *testing.T, hold registry.BlobHold, f namespace.Fence) {
	t.Helper()

	if err := h.Store.HoldBlobs(t.Context(), hold, f); err != nil {
		t.Fatalf("HoldBlobs: %v", err)
	}
}

// testPublishNeedsHold publishes with no hold, with a hold of another publish,
// with a hold on some of the files, with a hold that was released and with a
// hold that ended. The store stores no release and no entry.
func testPublishNeedsHold(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	r := provider("payments", v100)

	part, released, ended := holdOf(t, sumA), holdOf(t, r.FileHashes()...), holdOf(t, r.FileHashes()...)
	h.mustHold(t, holdOf(t, r.FileHashes()...), f)
	h.mustHold(t, part, f)
	h.mustHold(t, released, f)

	if err := h.Store.ReleaseBlobs(t.Context(), released, f); err != nil {
		t.Fatalf("ReleaseBlobs: %v", err)
	}

	h.mustHold(t, ended, f)

	refused := func(name string, hold registry.BlobHold) {
		t.Helper()

		if err := h.Store.Publish(t.Context(), r, hold, f, entry(acme)); !errors.Is(err, registry.ErrHoldEnded) {
			t.Fatalf("Publish with %s = %v, want ErrHoldEnded", name, err)
		}
	}

	refused("the zero hold", registry.BlobHold{})
	refused("a hold that was not taken", holdOf(t, r.FileHashes()...))
	refused("a hold on some of the files", part)
	refused("a released hold", released)

	h.ExpireHolds(t)
	refused("a hold that ended", ended)

	expectNoReleases(t, *h, r.Address)

	if n := len(publishEntries(t, *h)); n != 0 {
		t.Fatalf("%d publish entries, want 0", n)
	}

	mustPublish(t, *h, r, f)
}

// testTwoPublishes holds the same files for two publishes. The hold of one
// publish does not count for the other one. A hold on every file but one, for
// each of the files in turn, stores no release, also while another publish
// holds the missing file. A delete of one file refuses the whole hold, and the
// refused hold keeps no other file.
func testTwoPublishes(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	c := h.claim(t)
	r := provider("payments", v100)
	files := r.FileHashes()

	first, second := holdOf(t, files...), holdOf(t, files...)
	h.mustHold(t, first, f)
	h.mustHold(t, second, f)

	if err := h.Store.ReleaseBlobs(t.Context(), first, f); err != nil {
		t.Fatalf("ReleaseBlobs: %v", err)
	}

	refused := func(name string, hold registry.BlobHold) {
		t.Helper()

		if err := h.Store.Publish(t.Context(), r, hold, f, entry(acme)); !errors.Is(err, registry.ErrHoldEnded) {
			t.Fatalf("Publish with %s = %v, want ErrHoldEnded", name, err)
		}
	}

	refused("the released hold of the first publish", first)

	for i := range files {
		part := holdOf(t, slices.Delete(slices.Clone(files), i, i+1)...)
		h.mustHold(t, part, f)
		refused("a hold with no file "+files[i], part)
	}

	expectNoReleases(t, *h, r.Address)

	if err := h.Store.Publish(t.Context(), r, second, f, entry(acme)); err != nil {
		t.Fatalf("Publish with the hold of the second publish: %v", err)
	}

	del := h.deleteOf(t, acme, sumD, c)
	h.mustTake(t, del, f)

	err := h.Store.HoldBlobs(t.Context(), holdOf(t, hashNo(1), sumD, hashNo(0)), f)
	if !errors.Is(err, registry.ErrBlobDeleting) {
		t.Fatalf("HoldBlobs with one file under delete = %v, want ErrBlobDeleting", err)
	}

	h.mustTake(t, h.deleteOf(t, acme, hashNo(0), c), f)
	h.mustTake(t, h.deleteOf(t, acme, hashNo(1), c), f)
}

func testRepeatNeedsNoHold(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	r := provider("payments", v100)
	mustPublish(t, *h, r, f)

	if err := h.Store.Publish(t.Context(), r, registry.BlobHold{}, f, entry(acme)); err != nil {
		t.Fatalf("repeat with no hold = %v, want nil", err)
	}
}

// testDeleteRefusesNamed sends a delete of each file that a release names: the
// archive, the checksums file and the signature. A revoked release names its
// files too. A blob of the same hash in another namespace is free.
func testDeleteRefusesNamed(t *testing.T, h *Harness) {
	t.Helper()

	f, other := homed(t, *h, acme), homed(t, *h, beta)
	c := h.claim(t)

	r := provider("payments", v100)
	r.Archives[0].SHA256 = sumC
	r.Files = []registry.StoredFile{
		{SHA256: sumA, Size: archiveSize, MD5: strings.Repeat("a", md5Length)},
		{SHA256: sumB, Size: archiveSize, MD5: strings.Repeat("b", md5Length)},
		{SHA256: sumC, Size: archiveSize, MD5: strings.Repeat("c", md5Length)},
	}
	mustPublish(t, *h, r, f)

	for _, hash := range []string{sumA, sumB, sumC} {
		h.expectRefusedDelete(t, h.deleteOf(t, acme, hash, c), f, registry.ErrBlobInUse)
	}

	h.mustTake(t, h.deleteOf(t, acme, sumD, c), f)
	h.mustTake(t, h.deleteOf(t, beta, sumA, c), other)
}

// testDeleteRefusesDamaged proves that a row that does not decode keeps its
// blobs: the store serves no such release, and its files stay for the repair.
func testDeleteRefusesDamaged(t *testing.T, h *Harness) {
	t.Helper()

	if h.DamageReleases == nil {
		t.Skip("the store holds no text")
	}

	f := homed(t, *h, acme)
	r := provider("payments", v100)
	r.Archives[0].SHA256 = sumC
	mustPublish(t, *h, r, f)
	h.DamageReleases(t)

	if _, err := h.Store.Get(t.Context(), r.Address, v100); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("Get of a damaged release = %v, want ErrNotFound", err)
	}

	h.expectRefusedDelete(t, h.deleteOf(t, acme, sumC, h.claim(t)), f, registry.ErrBlobInUse)

	left, err := h.Store.UnnamedBlobs(t.Context(), h.ID(t, acme), []string{sumC, sumD})
	if err != nil || !slices.Equal(left, []string{sumD}) {
		t.Fatalf("UnnamedBlobs = %v, %v, want only %s", left, err, sumD)
	}
}

func testDeleteRefusesHeld(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	c := h.claim(t)
	first, second := holdOf(t, sumA), holdOf(t, sumA, sumB)
	h.mustHold(t, first, f)
	h.mustHold(t, second, f)

	// The end of one hold leaves the hold of the other publish.
	if err := h.Store.ReleaseBlobs(t.Context(), first, f); err != nil {
		t.Fatalf("ReleaseBlobs: %v", err)
	}

	h.expectRefusedDelete(t, h.deleteOf(t, acme, sumA, c), f, registry.ErrBlobInUse)

	h.ExpireHolds(t)
	h.mustTake(t, h.deleteOf(t, acme, sumA, c), f)
}

// testDeleteKeepsPublishBack holds the order of a delete that came first: each
// publish of the content waits until the delete ended, or until its hold ended.
// A second delete of the same blob can run: both keep the publish back.
func testDeleteKeepsPublishBack(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	c := h.claim(t)
	one, two := h.deleteOf(t, acme, sumA, c), h.deleteOf(t, acme, sumA, c)
	h.mustTake(t, one, f)
	h.mustTake(t, two, f)

	refused := func(when string) {
		t.Helper()

		hold := holdOf(t, sumA, sumB)
		if err := h.Store.HoldBlobs(t.Context(), hold, f); !errors.Is(err, registry.ErrBlobDeleting) {
			t.Fatalf("HoldBlobs %s = %v, want ErrBlobDeleting", when, err)
		}
	}

	refused("during two deletes")

	if err := h.Store.EndBlobDelete(t.Context(), one, f); err != nil {
		t.Fatalf("EndBlobDelete: %v", err)
	}

	refused("during the second delete")
	h.mustHold(t, holdOf(t, sumB), f)

	if err := h.Store.EndBlobDelete(t.Context(), two, f); err != nil {
		t.Fatalf("EndBlobDelete: %v", err)
	}

	h.mustHold(t, holdOf(t, sumA), f)

	// A delete that never reported its end keeps publishes back until its hold
	// ends.
	h.mustTake(t, h.deleteOf(t, acme, sumD, c), f)

	if err := h.Store.HoldBlobs(t.Context(), holdOf(t, sumD), f); !errors.Is(err, registry.ErrBlobDeleting) {
		t.Fatalf("HoldBlobs after a delete with no end = %v, want ErrBlobDeleting", err)
	}

	h.ExpireHolds(t)
	h.mustHold(t, holdOf(t, sumD), f)
}

// testPublishDeleteRace runs a publish and a delete of one blob at one time.
// Exactly one of the two takes the blob in each round.
func testPublishDeleteRace(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	c := h.claim(t)

	for i := range raceRounds {
		hash := hashNo(i)
		hold, del := holdOf(t, hash), h.deleteOf(t, acme, hash, c)

		var (
			wg               sync.WaitGroup
			holdErr, takeErr error
		)

		wg.Go(func() { holdErr = h.Store.HoldBlobs(t.Context(), hold, f) })
		wg.Go(func() { takeErr = h.Store.TakeBlobDelete(t.Context(), del, f, deleteEntry(acme)) })
		wg.Wait()

		publishWon := holdErr == nil && errors.Is(takeErr, registry.ErrBlobInUse)
		deleteWon := takeErr == nil && errors.Is(holdErr, registry.ErrBlobDeleting)

		if publishWon == deleteWon {
			t.Fatalf("round %d: hold = %v, delete = %v, want exactly one of them", i, holdErr, takeErr)
		}
	}
}

// hashNo returns a content hash for the number i.
func hashNo(i int) string {
	const digits = "0123456789abcdef"

	tail := string(digits[i/len(digits)]) + string(digits[i%len(digits)])

	return strings.Repeat("e", registry.SHA256Length-len(tail)) + tail
}

// testDeleteStaleClaim sends a delete under a claim that another instance took
// over, under a claim that ended with no takeover, and under a claim with
// another token. The new holder deletes.
func testDeleteStaleClaim(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	old := h.claim(t)

	h.ExpireClaims(t)
	h.expectRefusedDelete(t, h.deleteOf(t, acme, sumA, old), f, durable.ErrClaimLost)

	fresh := h.take(t, "two")
	h.expectRefusedDelete(t, h.deleteOf(t, acme, sumA, old), f, durable.ErrClaimLost)

	forged := fresh
	forged.Token--
	h.expectRefusedDelete(t, h.deleteOf(t, acme, sumA, forged), f, durable.ErrClaimLost)

	forged = fresh
	forged.Owner = "one"
	h.expectRefusedDelete(t, h.deleteOf(t, acme, sumA, forged), f, durable.ErrClaimLost)
	var none durable.Claim

	h.expectRefusedDelete(t, h.deleteOf(t, acme, sumA, none), f, durable.ErrClaimLost)

	h.mustTake(t, h.deleteOf(t, acme, sumA, fresh), f)
}

func testDeleteOtherNamespace(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	homed(t, *h, beta)
	c := h.claim(t)

	h.expectRefusedDelete(t, h.deleteOf(t, beta, sumA, c), f, namespace.ErrFenced)
	h.expectRefusedDelete(t, h.deleteOf(t, acme, sumA, c), stale(f), namespace.ErrFenced)
}

func testDeleteInvalid(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	homed(t, *h, beta)
	c := h.claim(t)

	h.expectRefusedDelete(t, registry.BlobDelete{}, f, registry.ErrInvalid)
	h.expectRefusedDelete(t, registry.NewBlobDelete(registry.SweepKey{}, c), f, registry.ErrInvalid)

	if err := h.Store.EndBlobDelete(t.Context(), registry.BlobDelete{}, f); !errors.Is(err, registry.ErrInvalid) {
		t.Fatalf("EndBlobDelete of the zero value = %v, want ErrInvalid", err)
	}

	noSubject := deleteEntry(acme)
	noSubject.Subject = ""

	other := deleteEntry(beta)

	for name, e := range map[string]*audit.Entry{"another namespace": &other, "no subject": &noSubject} {
		err := h.Store.TakeBlobDelete(t.Context(), h.deleteOf(t, acme, sumA, c), f, *e)
		if !errors.Is(err, audit.ErrInvalidEntry) {
			t.Fatalf("TakeBlobDelete with an entry of %s = %v, want ErrInvalidEntry", name, err)
		}
	}

	h.mustHold(t, holdOf(t, sumA), f)
}

func testHoldInvalid(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)

	if err := h.Store.HoldBlobs(t.Context(), registry.BlobHold{}, f); !errors.Is(err, registry.ErrInvalid) {
		t.Fatalf("HoldBlobs of the zero value = %v, want ErrInvalid", err)
	}

	if err := h.Store.ReleaseBlobs(t.Context(), registry.BlobHold{}, f); !errors.Is(err, registry.ErrInvalid) {
		t.Fatalf("ReleaseBlobs of the zero value = %v, want ErrInvalid", err)
	}

	if err := h.Store.HoldBlobs(t.Context(), holdOf(t, sumA), stale(f)); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("HoldBlobs with a stale fence = %v, want ErrFenced", err)
	}

	h.mustTake(t, h.deleteOf(t, acme, sumA, h.claim(t)), f)
}

func testDeleteStaged(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	id := h.ID(t, acme)

	key, err := registry.StagingKey(id, stagedToken)
	if err != nil {
		t.Fatalf("staging key: %v", err)
	}

	sweep, err := registry.ParseSweepKey(id, key)
	if err != nil {
		t.Fatalf("sweep key: %v", err)
	}

	var none durable.Claim

	h.expectRefusedDelete(t, registry.NewBlobDelete(sweep, none), f, durable.ErrClaimLost)
	h.mustTake(t, registry.NewBlobDelete(sweep, h.claim(t)), f)

	if n := h.deleteEntries(t, acme); n != 1 {
		t.Fatalf("%d delete entries, want 1", n)
	}
}

func testUnnamedBlobs(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	homed(t, *h, beta)

	r := provider("payments", v100)
	r.Archives[0].SHA256 = sumC
	mustPublish(t, *h, r, f)

	for _, tc := range []struct {
		ns   namespace.Name
		in   []string
		want []string
	}{
		{acme, []string{sumD, sumA, sumB, sumC}, []string{sumD}},
		{beta, []string{sumC, sumA}, []string{sumC, sumA}},
		{acme, nil, nil},
	} {
		got, err := h.Store.UnnamedBlobs(t.Context(), h.ID(t, tc.ns), tc.in)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("UnnamedBlobs(%s, %v) = %v, %v, want %v", tc.ns, tc.in, got, err, tc.want)
		}
	}

	for _, bad := range []string{"", "%", sumA + "a", strings.ToUpper(sumA)} {
		_, err := h.Store.UnnamedBlobs(t.Context(), h.ID(t, acme), []string{bad})
		if !errors.Is(err, registry.ErrInvalid) {
			t.Fatalf("UnnamedBlobs(%q) = %v, want ErrInvalid", bad, err)
		}
	}
}

func testHoldsMaintenance(t *testing.T, h *Harness) {
	t.Helper()

	if h.Maintenance == nil {
		t.Skip("the store has no installation state")
	}

	f := homed(t, *h, acme)
	claim := h.claim(t)
	d := h.deleteOf(t, acme, sumA, claim)
	h.Maintenance(t)

	err := h.Store.SetSweepCursor(t.Context(), claim, d.Key().Key())
	if !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("SetSweepCursor in maintenance mode = %v, want ErrInMaintenance", err)
	}

	if got, err := h.Store.SweepCursor(t.Context()); err != nil || got != "" {
		t.Fatalf("SweepCursor = %q, %v, want no place after the refusal", got, err)
	}

	h.expectRefusedDelete(t, d, f, maintenance.ErrInMaintenance)

	if err := h.Store.HoldBlobs(t.Context(), holdOf(t, sumA), f); !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("HoldBlobs in maintenance mode = %v, want ErrMaintenance", err)
	}
}

// holdersOf returns the hashes of the stored holds of holder in acme, in order.
func (h *Harness) holdersOf(t *testing.T, holder string) []string {
	t.Helper()

	var out []string

	for _, r := range h.HoldRows(t, acme) {
		if r.Holder == holder {
			out = append(out, r.Hash)
		}
	}

	slices.Sort(out)

	return out
}

// testHoldIsWhole puts the delete on the first, a middle and the last file of a
// hold. The refused hold stores no row for any other file. With no delete, the
// hold stores one row for each file.
func testHoldIsWhole(t *testing.T, h *Harness) {
	t.Helper()

	const files = 5

	f := homed(t, *h, acme)
	c := h.claim(t)
	hashes := make([]string, 0, files)

	for i := range files {
		hashes = append(hashes, hashNo(i))
	}

	for _, i := range []int{0, files / 2, files - 1} {
		d := h.deleteOf(t, acme, hashes[i], c)
		h.mustTake(t, d, f)

		if err := h.Store.HoldBlobs(t.Context(), holdOf(t, hashes...), f); !errors.Is(err, registry.ErrBlobDeleting) {
			t.Fatalf("HoldBlobs with file %d under delete = %v, want ErrBlobDeleting", i, err)
		}

		if rows := h.HoldRows(t, acme); len(rows) != 1 || rows[0].Holder != d.Holder() || !rows[0].Delete {
			t.Fatalf("holds after a refused hold = %v, want only the delete of file %d", rows, i)
		}

		if err := h.Store.EndBlobDelete(t.Context(), d, f); err != nil {
			t.Fatalf("EndBlobDelete: %v", err)
		}
	}

	hold := holdOf(t, hashes...)
	h.mustHold(t, hold, f)

	if got := h.holdersOf(t, hold.Holder()); !slices.Equal(got, hashes) {
		t.Fatalf("held files = %v, want %v", got, hashes)
	}
}

// testHoldLength compares the end of each kind of hold with the clock of the
// database.
func testHoldLength(t *testing.T, h *Harness) {
	t.Helper()

	// The time that the database can take between the hold and the read.
	const slack = time.Minute

	f := homed(t, *h, acme)
	h.mustHold(t, holdOf(t, sumA, sumB), f)
	h.mustTake(t, h.deleteOf(t, acme, sumD, h.claim(t)), f)

	// Two files of a publish and one of a delete.
	const holds = 3

	rows := h.HoldRows(t, acme)
	if len(rows) != holds {
		t.Fatalf("holds = %v, want %d", rows, holds)
	}

	for _, r := range rows {
		want := registry.PublishHoldTTL
		if r.Delete {
			want = registry.DeleteHoldTTL
		}

		if r.Left > want || r.Left < want-slack {
			t.Errorf("the hold %+v ends in %v, want %v", r, r.Left, want)
		}
	}
}

// testPublishEndsHold proves that a publish ends its hold in its own
// transaction, also a repeat, and leaves the hold of another publish. A refused
// publish keeps its hold.
func testPublishEndsHold(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	r := provider("payments", v100)
	files := r.FileHashes()

	first, repeat, other := holdOf(t, files...), holdOf(t, files...), holdOf(t, files...)
	for _, hold := range []registry.BlobHold{first, repeat, other} {
		h.mustHold(t, hold, f)
	}

	for name, hold := range map[string]registry.BlobHold{"first": first, "repeated": repeat} {
		if err := h.Store.Publish(t.Context(), r, hold, f, entry(acme)); err != nil {
			t.Fatalf("%s publish: %v", name, err)
		}

		if got := h.holdersOf(t, hold.Holder()); len(got) != 0 {
			t.Fatalf("held files after the %s publish = %v, want none", name, got)
		}
	}

	changed := r
	changed.SumsSHA256 = sumC

	err := h.Store.Publish(t.Context(), changed, other, f, entry(acme))
	if !errors.Is(err, registry.ErrVersionExists) {
		t.Fatalf("publish of other content = %v, want ErrVersionExists", err)
	}

	if got := h.holdersOf(t, other.Holder()); !slices.Equal(got, other.Hashes()) {
		t.Fatalf("held files of a refused publish = %v, want %v", got, other.Hashes())
	}
}

// testDeleteRefusesColumn gives each file of a release a hash of its own, so
// that one column alone names it: the checksums file, the signature and the
// archive. Then only the column of the stored files names the archive.
func testDeleteRefusesColumn(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	c := h.claim(t)

	r := provider("payments", v100)
	r.SumsSHA256, r.SignatureSHA256, r.Archives[0].SHA256 = sumA, sumB, sumC
	mustPublish(t, *h, r, f)

	kept := func(name, hash string) {
		t.Helper()

		h.expectRefusedDelete(t, h.deleteOf(t, acme, hash, c), f, registry.ErrBlobInUse)

		left, err := h.Store.UnnamedBlobs(t.Context(), h.ID(t, acme), []string{hash, sumD})
		if err != nil || !slices.Equal(left, []string{sumD}) {
			t.Fatalf("UnnamedBlobs of the %s = %v, %v, want only %s", name, left, err, sumD)
		}
	}

	kept("checksums file", sumA)
	kept("signature", sumB)
	kept("archive", sumC)

	if h.KeepStoredFiles == nil {
		return
	}

	stored := hashNo(0)
	r = provider("payments", "1.0.1")
	r.Archives[0].SHA256 = stored
	r.Files = []registry.StoredFile{{SHA256: stored, Size: archiveSize, MD5: strings.Repeat("a", md5Length)}}
	mustPublish(t, *h, r, f)
	h.KeepStoredFiles(t)

	kept("stored file", stored)
	// No column names the archive of the first release now.
	h.mustTake(t, h.deleteOf(t, acme, sumC, c), f)
}

// testEndNeedsFence sends the end of a publish hold and of a delete under a
// stale fence. Both holds stay live.
func testEndNeedsFence(t *testing.T, h *Harness) {
	t.Helper()

	f := homed(t, *h, acme)
	c := h.claim(t)
	hold, del := holdOf(t, sumA), h.deleteOf(t, acme, sumB, c)
	h.mustHold(t, hold, f)
	h.mustTake(t, del, f)

	if err := h.Store.ReleaseBlobs(t.Context(), hold, stale(f)); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("ReleaseBlobs with a stale fence = %v, want ErrFenced", err)
	}

	if err := h.Store.EndBlobDelete(t.Context(), del, stale(f)); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("EndBlobDelete with a stale fence = %v, want ErrFenced", err)
	}

	h.expectRefusedDelete(t, h.deleteOf(t, acme, sumA, c), f, registry.ErrBlobInUse)

	if err := h.Store.HoldBlobs(t.Context(), holdOf(t, sumB), f); !errors.Is(err, registry.ErrBlobDeleting) {
		t.Fatalf("HoldBlobs during the delete = %v, want ErrBlobDeleting", err)
	}
}

// testDeleteEntryRefused makes the append of the audit entry fail. The delete is
// refused and holds nothing.
func testDeleteEntryRefused(t *testing.T, h *Harness) {
	t.Helper()

	if h.RefuseEntries == nil {
		t.Skip("the append of an entry cannot fail")
	}

	f := homed(t, *h, acme)
	d := h.deleteOf(t, acme, sumA, h.claim(t))
	h.RefuseEntries(t)

	if err := h.Store.TakeBlobDelete(t.Context(), d, f, deleteEntry(acme)); err == nil {
		t.Fatal("TakeBlobDelete with an entry that is not stored = nil, want an error")
	}

	if rows := h.HoldRows(t, acme); len(rows) != 0 {
		t.Fatalf("holds after a refused delete = %v, want none", rows)
	}
}

// testChangeDuringWait commits a change while a call waits for the lock of the
// namespace. The call must see it: a check in the statement that takes the lock,
// or a clock from the start of the transaction, does not.
func testChangeDuringWait(t *testing.T, h *Harness) {
	t.Helper()

	if h.WhileLocked == nil {
		t.Skip("the store locks no row")
	}

	f := homed(t, *h, acme)
	c := h.claim(t)
	d := h.deleteOf(t, acme, sumD, c)

	added := holdRow{Hash: sumD, Holder: "suite-publish", Left: time.Minute, Delete: false}
	err := h.WhileLocked(t, acme, &added, func() error {
		return h.Store.TakeBlobDelete(t.Context(), d, f, deleteEntry(acme))
	})
	if !errors.Is(err, registry.ErrBlobInUse) {
		t.Fatalf("TakeBlobDelete after a publish took a hold = %v, want ErrBlobInUse", err)
	}

	other := holdOf(t, hashNo(0))

	added = holdRow{Hash: hashNo(0), Holder: "suite-delete", Left: time.Minute, Delete: true}
	err = h.WhileLocked(t, acme, &added, func() error {
		return h.Store.HoldBlobs(t.Context(), other, f)
	})
	if !errors.Is(err, registry.ErrBlobDeleting) {
		t.Fatalf("HoldBlobs after a delete took a hold = %v, want ErrBlobDeleting", err)
	}

	r := provider("payments", v100)
	hold := holdOf(t, r.FileHashes()...)
	h.mustHold(t, hold, f)

	err = h.WhileLocked(t, acme, nil, func() error {
		return h.Store.Publish(t.Context(), r, hold, f, entry(acme))
	})
	if !errors.Is(err, registry.ErrHoldEnded) {
		t.Fatalf("Publish after its hold ended = %v, want ErrHoldEnded", err)
	}

	expectNoReleases(t, *h, r.Address)

	// The hold of a delete that ends during the wait keeps no publish back.
	h.mustTake(t, h.deleteOf(t, acme, hashNo(1), c), f)

	err = h.WhileLocked(t, acme, nil, func() error {
		return h.Store.HoldBlobs(t.Context(), holdOf(t, hashNo(1)), f)
	})
	if err != nil {
		t.Fatalf("HoldBlobs after the hold of a delete ended = %v, want nil", err)
	}
}

// HoldCalls returns, by name, one valid call of each method of registry.BlobHolds and
// registry.SweepCursors, and of Publish. A test of an adapter uses them to prove a rule of all of them, for
// example that each one waits for a lock.
func HoldCalls(t *testing.T, h *Harness) map[string]func() error {
	t.Helper()

	f := homed(t, *h, acme)
	c := h.claim(t)
	r := provider("payments", v100)
	publish, hold, release := holdOf(t, r.FileHashes()...), holdOf(t, sumC), holdOf(t, sumC)
	take, end := h.deleteOf(t, acme, sumD, c), h.deleteOf(t, acme, hashNo(0), c)
	id := h.ID(t, acme)

	h.mustHold(t, publish, f)
	h.mustHold(t, release, f)
	h.mustTake(t, end, f)

	return map[string]func() error{
		"Publish":        func() error { return h.Store.Publish(t.Context(), r, publish, f, entry(acme)) },
		"HoldBlobs":      func() error { return h.Store.HoldBlobs(t.Context(), hold, f) },
		"ReleaseBlobs":   func() error { return h.Store.ReleaseBlobs(t.Context(), release, f) },
		"TakeBlobDelete": func() error { return h.Store.TakeBlobDelete(t.Context(), take, f, deleteEntry(acme)) },
		"EndBlobDelete":  func() error { return h.Store.EndBlobDelete(t.Context(), end, f) },
		"SetSweepCursor": func() error { return h.Store.SetSweepCursor(t.Context(), c, take.Key().Key()) },
		"SweepCursor": func() error {
			_, err := h.Store.SweepCursor(t.Context())

			return err
		},
		"UnnamedBlobs": func() error {
			_, err := h.Store.UnnamedBlobs(t.Context(), id, []string{sumD})

			return err
		},
	}
}

// testSweepCursor stores the place of the walk, and refuses a key that is not a
// registry blob and a write under a claim that is not live. A damaged place is
// ErrInvalid, and the next write replaces it.
func testSweepCursor(t *testing.T, h *Harness) {
	t.Helper()

	homed(t, *h, acme)

	stale := h.claim(t)
	key := h.deleteOf(t, acme, sumA, stale).Key().Key()

	place := func(want blob.Key) {
		t.Helper()

		if got, err := h.Store.SweepCursor(t.Context()); err != nil || got != want {
			t.Fatalf("SweepCursor = %q, %v, want %q", got, err, want)
		}
	}

	place("")

	if err := h.Store.SetSweepCursor(t.Context(), stale, key); err != nil {
		t.Fatalf("SetSweepCursor: %v", err)
	}

	place(key)

	for _, bad := range []blob.Key{
		"namespaces", "stacks/x/registry/sha256/" + sumA, "namespaces/../registry/sha256/" + sumA,
		key[:len(key)-1], key + "/x",
	} {
		if err := h.Store.SetSweepCursor(t.Context(), stale, bad); !errors.Is(err, registry.ErrInvalid) {
			t.Errorf("SetSweepCursor(%q) = %v, want ErrInvalid", bad, err)
		}
	}

	h.ExpireClaims(t)
	live := h.take(t, "two")

	if err := h.Store.SetSweepCursor(t.Context(), stale, ""); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("SetSweepCursor of a lost claim = %v, want ErrClaimLost", err)
	}

	place(key)
	h.DamageCursor(t)

	if _, err := h.Store.SweepCursor(t.Context()); !errors.Is(err, registry.ErrInvalid) {
		t.Fatalf("SweepCursor of a damaged place = %v, want ErrInvalid", err)
	}

	if err := h.Store.SetSweepCursor(t.Context(), live, ""); err != nil {
		t.Fatalf("SetSweepCursor: %v", err)
	}

	place("")
}
