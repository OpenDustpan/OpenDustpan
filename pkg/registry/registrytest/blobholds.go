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
	d := h.deleteOf(t, acme, sumA, h.claim(t))
	h.Maintenance(t)

	h.expectRefusedDelete(t, d, f, maintenance.ErrInMaintenance)

	if err := h.Store.HoldBlobs(t.Context(), holdOf(t, sumA), f); !errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("HoldBlobs in maintenance mode = %v, want ErrMaintenance", err)
	}
}
