package storetest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pulumijournal"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/stack/stacktest"
)

// EventRows reads and changes the stored rows of update_events with direct
// SQL, so a case can see the bytes at rest and damage them.
type EventRows interface {
	// EventPayloads returns the stored payload of every event row.
	EventPayloads(ctx context.Context) ([][]byte, error)
	// SwapEventPayloads swaps the stored payloads of the event a of update
	// au and the event b of update bu.
	SwapEventPayloads(ctx context.Context, au stack.UpdateID, a int64, bu stack.UpdateID, b int64) error
}

// EventSealStore is a store for the sealing cases of the update events: the
// update ports, the item key index with its seed, and direct SQL on the event rows.
type EventSealStore interface {
	UpdatesStore
	secrettest.ItemKeyStore
	EventRows
	// SetState sets the installation state, so a case can start maintenance mode.
	SetState(ctx context.Context, state maintenance.State) error
}

// EventSealFactory returns a fresh, empty store for one case.
type EventSealFactory func(t *testing.T) EventSealStore

// sealInstallation is the installation of the namespace of the cases.
const sealInstallation = "local"

// eventCanary is a secret value that a program printed. It must never be in
// a stored row.
const eventCanary = "s3cr3t-event-canary-7f1c"

// RunEventSealing runs the cases of the sealing of update event payloads with
// the item key of each update, over a real secret.ItemKeySealer:
//
//	storetest.RunEventSealing(t, func(t *testing.T) storetest.EventSealStore { return newStore(t) })
func RunEventSealing(t *testing.T, newStore EventSealFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, r *sealRig)
		name string
	}{
		{name: "a stored event payload holds no plain text", test: testEventsStoredSealed},
		{name: "the item key record commits with the update", test: testUpdateKeyCommits},
		{name: "a preview gets its own item key", test: testPreviewKey},
		{name: "a failed key write stores no update", test: testUpdateKeyRollsBack},
		{name: "no key or the key of another item stores no update", test: testUpdateKeyRefused},
		{name: "a shredded stored key stores no update", test: testUpdateKeyShredded},
		{name: "a stale fence creates no update and no key record", test: testUpdateStaleFence},
		{name: "a second create of one update keeps the first key record", test: testUpdateKeyStored},
		{name: "a failed key blob write starts no create", test: testUpdateFailedKeyBlob},
		{name: "a create that the store refuses leaves no key blob", test: testUpdateRefusedKeyBlob},
		{name: "a create in maintenance mode leaves no key blob", test: testUpdateMaintenanceKeyBlob},
		{name: "an unknown answer of a create keeps the key blob", test: testUpdateUnknownKeyBlob},
		{name: "a slow blob store does not hold the namespace", test: testUpdateSlowBlobs},
		{name: "a payload moved to another sequence does not open", test: testEventSwapSequence},
		{name: "a payload moved to another update does not open", test: testEventSwapUpdate},
		{name: "a payload moved to an update of another stack does not open", test: testEventSwapStack},
		{name: "a shredded key refuses the write and the read of events", test: testEventsShredded},
		{name: "the item key of an update seals its events and not its state", test: testUpdateKeySealsNoState},
		{name: "the item key of an update does not seal its journal", test: testUpdateKeySealsNoJournal},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newSealRig(t, newStore(t)))
		})
	}
}

// sealRig is the store of one case, a stack in it, and the update service
// over a real item key sealer.
type sealRig struct {
	store   EventSealStore
	updates *stack.Updates
	ref     stack.Ref
	stackID stack.ID
	fence   namespace.Fence
}

// newSealRig creates the namespace "acme" and the stack "acme/web/prod" in
// store, and builds the update service.
func newSealRig(t *testing.T, store EventSealStore) *sealRig {
	t.Helper()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: now(), Name: "acme", PrimaryInstallation: sealInstallation,
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := store.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	st := newStack(ns.Name, "web", "prod")
	if err := store.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	PlaceStack(t, store, st.Ref)

	return &sealRig{
		store: store, updates: sealUpdates(t, store, openCaseBlobsIn(t, t.TempDir())), ref: st.Ref, stackID: st.ID,
		fence: ns.Fence(),
	}
}

// sealUpdates builds the update service over store, with the wrapped item keys
// in keyBlobs.
func sealUpdates(t *testing.T, store EventSealStore, keyBlobs blob.Store) *stack.Updates {
	t.Helper()

	nsSvc, err := namespace.NewService(namespace.Config{Store: store, Now: nil, Installation: sealInstallation})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	live, refusals := openCaseBlobsIn(t, t.TempDir()), stacktest.NewRefusals()

	journal, err := stack.NewJournalEntries(live, store, pulumijournal.Verifier{}, 1<<20, refusals)
	if err != nil {
		t.Fatalf("journal writer: %v", err)
	}

	updates, err := stack.NewUpdates(stack.UpdatesConfig{
		SupersededGrace:    nil,
		CheckpointSweep:    stacktest.CheckpointSweep(t),
		Membership:         stacktest.PlacedAll(),
		Sealer:             realItemSealer(t, store, keyBlobs),
		BlobGuard:          blobguardtest.None{},
		ManualLocks:        nil,
		JobWrites:          nil,
		Updates:            store,
		Tokens:             nil,
		Checkpoints:        store,
		Events:             store,
		Namespaces:         nsSvc,
		Stacks:             store,
		Blobs:              live,
		Refusals:           refusals,
		Now:                nil,
		Logger:             nil,
		MaxCheckpointBytes: 0,
		Journal:            journal,
		Replayer:           pulumijournal.NewReplayer(time.Now, ""),
		OnDeleteWait:       nil,
	})
	if err != nil {
		t.Fatalf("update service: %v", err)
	}

	return updates
}

// itemKeySource is the part of a store that a secret.ItemKeySealer reads.
type itemKeySource interface {
	secret.ItemKeyIndex
	secret.NamespaceReader
}

// itemSealerWrapper supplies the same test key to the item sealer and restore.
func itemSealerWrapper(t *testing.T) *secret.BuiltinWrapper {
	t.Helper()

	wrapper, err := secret.NewBuiltinWrapper(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	return wrapper
}

// realItemSealer returns a secret.ItemKeySealer over the item key records of
// store, wrapped key blobs in keyBlobs and a fixed key-encryption key.
func realItemSealer(t *testing.T, store itemKeySource, keyBlobs blob.Store) *secret.ItemKeySealer {
	t.Helper()

	blobs, err := secret.NewItemKeyBlobs(keyBlobs, stacktest.NewRefusals(), itemKeyNoRefusals{})
	if err != nil {
		t.Fatalf("item key blobs: %v", err)
	}

	sealer, err := secret.NewItemKeySealer(secret.ItemSealerConfig{
		Index: store, Blobs: blobs, Wrapper: itemSealerWrapper(t), Namespaces: store, Now: nil,
	})
	if err != nil {
		t.Fatalf("item key sealer: %v", err)
	}

	return sealer
}

// start creates and starts an update of the rig with plan.
func (r *sealRig) start(t *testing.T, plan stack.Plan) stack.Started {
	t.Helper()

	u, err := r.updates.Create(t.Context(), r.ref, plan)
	if err != nil {
		t.Fatalf("create update: %v", err)
	}

	started, err := r.updates.Start(t.Context(), r.ref, u.ID)
	if err != nil {
		t.Fatalf("start update: %v", err)
	}

	return started
}

// diagnostic returns the payload of a diagnostic event with message, as the
// Pulumi CLI sends it for a line that the program printed.
func diagnostic(seq int, message string) []byte {
	return []byte(`{"sequence":` + strconv.Itoa(seq) + `,"timestamp":1,"diagnosticEvent":{"message":"` +
		message + `\n","color":"raw","severity":"info"}}`)
}

// appendDiagnostics appends one diagnostic event for each message, with the
// sequences 0, 1, and so on.
func (r *sealRig) appendDiagnostics(t *testing.T, s stack.Started, messages ...string) []stack.Event {
	t.Helper()

	events := make([]stack.Event, 0, len(messages))
	for i, m := range messages {
		events = append(events, stack.Event{
			Timestamp: time.UnixMilli(int64(1000 + i)).UTC(), Payload: diagnostic(i, m), Sequence: int64(i),
		})
	}

	if err := r.updates.AppendEvents(t.Context(), r.ref, s.Update.ID, s.Token, events); err != nil {
		t.Fatalf("append events: %v", err)
	}

	return events
}

// itemOf returns the item key reference of the update id of the rig.
func (r *sealRig) itemOf(t *testing.T, id stack.UpdateID) secret.ItemRef {
	t.Helper()

	ref, err := stack.UpdateItem(r.ref.Namespace, r.stackID, id)
	if err != nil {
		t.Fatalf("item of update %s: %v", id, err)
	}

	return ref
}

func testEventsStoredSealed(t *testing.T, r *sealRig) {
	t.Helper()

	s := r.start(t, mutating())
	sent := r.appendDiagnostics(t, s, "stdout-literal "+eventCanary, "plain line")

	rows, err := r.store.EventPayloads(t.Context())
	if err != nil {
		t.Fatalf("read event rows: %v", err)
	}

	if len(rows) != len(sent) {
		t.Fatalf("event rows = %d, want %d", len(rows), len(sent))
	}

	for i, row := range rows {
		if bytes.Contains(row, []byte(eventCanary)) || bytes.Contains(row, []byte("plain line")) ||
			bytes.Contains(row, []byte("diagnosticEvent")) {
			t.Fatalf("event row %d holds plain text", i)
		}
	}

	got, err := r.updates.Events(t.Context(), r.ref, s.Update.ID, -1, 10)
	if err != nil {
		t.Fatalf("read events: %v", err)
	}

	if len(got) != len(sent) {
		t.Fatalf("events = %d, want %d", len(got), len(sent))
	}

	for i := range sent {
		if !bytes.Equal(got[i].Payload, sent[i].Payload) || got[i].Sequence != sent[i].Sequence {
			t.Fatalf("event %d = %q, want %q", i, got[i].Payload, sent[i].Payload)
		}
	}
}

func testUpdateKeyCommits(t *testing.T, r *sealRig) {
	t.Helper()

	u, err := r.updates.Create(t.Context(), r.ref, mutating())
	if err != nil {
		t.Fatalf("create update: %v", err)
	}

	k, err := r.store.GetItemKey(t.Context(), r.itemOf(t, u.ID))
	if err != nil {
		t.Fatalf("item key of the update: %v", err)
	}

	if k.Ref.Kind != secret.ItemKindState || k.Ref.Item != u.ID.String() || k.Ref.Scope.ID != string(r.stackID) {
		t.Fatalf("item key names %s, want the update %s of stack %s", k.Ref, u.ID, r.stackID)
	}
}

func testPreviewKey(t *testing.T, r *sealRig) {
	t.Helper()

	s := r.start(t, preview())
	r.appendDiagnostics(t, s, "preview "+eventCanary)

	if _, err := r.store.GetItemKey(t.Context(), r.itemOf(t, s.Update.ID)); err != nil {
		t.Fatalf("item key of the preview: %v", err)
	}

	rows, err := r.store.EventPayloads(t.Context())
	if err != nil {
		t.Fatalf("read event rows: %v", err)
	}

	for i, row := range rows {
		if bytes.Contains(row, []byte(eventCanary)) {
			t.Fatalf("event row %d of the preview holds plain text", i)
		}
	}
}

// wantNoUpdate checks that neither the update id nor a record of ref is stored.
func wantNoUpdate(t *testing.T, r *sealRig, id stack.UpdateID, ref secret.ItemRef) {
	t.Helper()

	if _, err := r.store.GetUpdate(t.Context(), r.ref, id); !errors.Is(err, stack.ErrUpdateNotFound) {
		t.Errorf("update after a failed create: err = %v, want ErrUpdateNotFound", err)
	}

	if _, err := r.store.GetItemKey(t.Context(), ref); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Errorf("key record after a failed create: err = %v, want ErrKeyNotFound", err)
	}
}

// testUpdateKeyRollsBack sends a key whose deadline passed. The store refuses it
// after it wrote the update row, so the row must go with the transaction.
func testUpdateKeyRollsBack(t *testing.T, r *sealRig) {
	t.Helper()

	u := newUpdate(r.ref, "rolled", mutating(), "", 0)
	ref := r.itemOf(t, u.ID)

	err := r.store.CreateUpdate(t.Context(), u, secrettest.PreparedKeyFor(t, ref, -time.Second), r.fence)
	if !errors.Is(err, secret.ErrItemKeyAttemptExpired) {
		t.Fatalf("create update with a late key: err = %v, want ErrItemKeyAttemptExpired", err)
	}

	wantNoUpdate(t, r, u.ID, ref)
}

// testUpdateKeyRefused sends the zero key, and valid keys that are not the key
// of the update of the stack that the transaction resolves. The last case is a
// key of a stack of the same name that was deleted.
func testUpdateKeyRefused(t *testing.T, r *sealRig) {
	t.Helper()

	u := newUpdate(r.ref, "refused", mutating(), "", 0)
	want := r.itemOf(t, u.ID)

	otherNamespace, otherKind, otherStack := want, want, want
	otherNamespace.Scope.Namespace = "another"
	otherKind.Kind = secret.ItemKindPlan
	otherStack.Scope.ID = "stk-deleted"

	var zero secret.PreparedItemKey

	for name, key := range map[string]*secret.PreparedItemKey{
		"no key":                          &zero,
		"the key of another update":       new(secrettest.PreparedKey(t, r.itemOf(t, "another"))),
		"the key of another kind":         new(secrettest.PreparedKey(t, otherKind)),
		"the key of another namespace":    new(secrettest.PreparedKey(t, otherNamespace)),
		"the key of a stack that is gone": new(secrettest.PreparedKey(t, otherStack)),
	} {
		if err := r.store.CreateUpdate(t.Context(), u, *key, r.fence); !errors.Is(err, secret.ErrInvalidItemRef) {
			t.Errorf("create update with %s: err = %v, want ErrInvalidItemRef", name, err)
		}

		wantNoUpdate(t, r, u.ID, want)

		if _, err := r.store.GetItemKey(t.Context(), key.Ref()); err == nil {
			t.Errorf("create update with %s left a record of that key", name)
		}
	}
}

// testUpdateKeyShredded checks that an update never gets a key back that was
// shredded.
func testUpdateKeyShredded(t *testing.T, r *sealRig) {
	t.Helper()

	u := newUpdate(r.ref, "shredded", mutating(), "", 0)
	ref := r.itemOf(t, u.ID)

	if _, err := r.store.SeedItemKey(t.Context(), secrettest.PreparedKey(t, ref), r.fence); err != nil {
		t.Fatalf("seed item key: %v", err)
	}

	if _, err := r.store.ShredItemKey(t.Context(), ref, now(), r.fence); err != nil {
		t.Fatalf("shred item key: %v", err)
	}

	err := r.store.CreateUpdate(t.Context(), u, secrettest.PreparedKey(t, ref), r.fence)
	if !errors.Is(err, secret.ErrShredded) {
		t.Fatalf("create update with a shredded stored key: err = %v, want ErrShredded", err)
	}

	if _, err := r.store.GetUpdate(t.Context(), r.ref, u.ID); !errors.Is(err, stack.ErrUpdateNotFound) {
		t.Errorf("update after a failed create: err = %v, want ErrUpdateNotFound", err)
	}
}

// testUpdateStaleFence sends a valid key with a stale fence straight to the store.
func testUpdateStaleFence(t *testing.T, r *sealRig) {
	t.Helper()

	u := newUpdate(r.ref, "stale", mutating(), "", 0)
	ref := r.itemOf(t, u.ID)
	stale := r.fence
	stale.FailoverVersion--

	err := r.store.CreateUpdate(t.Context(), u, secrettest.PreparedKey(t, ref), stale)
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("create update with a stale fence: err = %v, want ErrFenced", err)
	}

	wantNoUpdate(t, r, u.ID, ref)
}

// testUpdateKeyStored creates an update whose key record is stored, and then the
// same update again, each time with a new key. The first record stays each time.
func testUpdateKeyStored(t *testing.T, r *sealRig) {
	t.Helper()

	u := newUpdate(r.ref, "stored", mutating(), "", 0)
	ref := r.itemOf(t, u.ID)

	first, err := r.store.SeedItemKey(t.Context(), secrettest.PreparedKey(t, ref), r.fence)
	if err != nil {
		t.Fatalf("seed item key: %v", err)
	}

	wantFirst := func(after string) {
		if k, getErr := r.store.GetItemKey(t.Context(), ref); getErr != nil || k.ID != first.ID {
			t.Errorf("record after %s = %s, %v, want the first record %s", after, k.ID, getErr, first.ID)
		}
	}

	if err = r.store.CreateUpdate(t.Context(), u, secrettest.PreparedKey(t, ref), r.fence); err != nil {
		t.Fatalf("create update with a stored key: %v", err)
	}

	wantFirst("the create")

	if err = r.store.CreateUpdate(t.Context(), u, secrettest.PreparedKey(t, ref), r.fence); err == nil {
		t.Error("a second create of one update succeeded")
	}

	wantFirst("the second create")
}

// errUpdateKeyBlob is the failure of a blob store that writes no key blob.
var errUpdateKeyBlob = errors.New("key blob store down")

// failingKeyBlobs is a blob store that refuses each write.
type failingKeyBlobs struct{ blob.Store }

func (failingKeyBlobs) Put(context.Context, blob.Key, io.Reader) error { return errUpdateKeyBlob }

// countingCreates counts the creates that reach the store.
type countingCreates struct {
	EventSealStore

	creates int
}

func (c *countingCreates) CreateUpdate(
	ctx context.Context, u stack.Update, key secret.PreparedItemKey, fence namespace.Fence,
) error {
	c.creates++

	return c.EventSealStore.CreateUpdate(ctx, u, key, fence)
}

// testUpdateFailedKeyBlob checks that no record can name a blob that was never
// written: the service asks the store for nothing.
func testUpdateFailedKeyBlob(t *testing.T, r *sealRig) {
	t.Helper()

	store := &countingCreates{EventSealStore: r.store, creates: 0}
	updates := sealUpdates(t, store, failingKeyBlobs{Store: openCaseBlobsIn(t, t.TempDir())})

	if _, err := updates.Create(t.Context(), r.ref, mutating()); !errors.Is(err, errUpdateKeyBlob) {
		t.Fatalf("create with a failed key blob write: err = %v, want the failure", err)
	}

	if store.creates != 0 {
		t.Errorf("the service created %d updates with no key blob", store.creates)
	}
}

// errLostCreate is the answer of a store that does not know if it committed.
var errLostCreate = errors.New("lost the answer of the create")

// changedCreates changes the creates that reach the store.
type changedCreates struct {
	EventSealStore

	create func(u stack.Update, key secret.PreparedItemKey, fence namespace.Fence) error
}

func (c changedCreates) CreateUpdate(
	_ context.Context, u stack.Update, key secret.PreparedItemKey, fence namespace.Fence,
) error {
	return c.create(u, key, fence)
}

// wantKeyBlobs fails t unless blobs holds want item key blobs.
func wantKeyBlobs(t *testing.T, blobs blob.Store, name string, want int) {
	t.Helper()

	page, err := blobs.ListPage(t.Context(), blob.PageRequest{Prefix: "", After: "", Limit: blob.MaxPageLimit})
	if err != nil {
		t.Fatalf("list key blobs: %v", err)
	}

	if len(page.Objects) != want {
		t.Errorf("%s: %d key blobs, want %d", name, len(page.Objects), want)
	}
}

// testUpdateRefusedKeyBlob ends the fence between the write of the key blob and the
// create. The refusal proves that no record names the blob.
func testUpdateRefusedKeyBlob(t *testing.T, r *sealRig) {
	t.Helper()

	blobs := openCaseBlobsIn(t, t.TempDir())
	store := changedCreates{
		EventSealStore: r.store,
		create: func(u stack.Update, key secret.PreparedItemKey, fence namespace.Fence) error {
			wantKeyBlobs(t, blobs, "before the create", 1)

			fence.FailoverVersion--

			return r.store.CreateUpdate(t.Context(), u, key, fence)
		},
	}

	_, err := sealUpdates(t, store, blobs).Create(t.Context(), r.ref, mutating())
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("create with a fence that ended = %v, want ErrFenced", err)
	}

	wantKeyBlobs(t, blobs, "after the refusal", 0)
}

// testUpdateMaintenanceKeyBlob starts maintenance mode between the write of the key
// blob and the create. The store refuses the create before it writes, so no record
// names the blob. A client that tries again leaves no blob for each try.
func testUpdateMaintenanceKeyBlob(t *testing.T, r *sealRig) {
	t.Helper()

	blobs := openCaseBlobsIn(t, t.TempDir())
	store := changedCreates{
		EventSealStore: r.store,
		create: func(u stack.Update, key secret.PreparedItemKey, fence namespace.Fence) error {
			wantKeyBlobs(t, blobs, "before the create", 1)

			if err := r.store.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
				t.Fatalf("start maintenance mode: %v", err)
			}

			return r.store.CreateUpdate(t.Context(), u, key, fence)
		},
	}

	for range 2 {
		_, err := sealUpdates(t, store, blobs).Create(t.Context(), r.ref, mutating())
		if !errors.Is(err, maintenance.ErrInMaintenance) {
			t.Fatalf("create in maintenance mode = %v, want ErrInMaintenance", err)
		}

		wantKeyBlobs(t, blobs, "after the refusal", 0)
	}
}

// testUpdateUnknownKeyBlob loses the answer of a create, with and without a commit,
// and gives a refusal for a create that did commit. The key blob stays each time: a
// record can name it.
func testUpdateUnknownKeyBlob(t *testing.T, r *sealRig) {
	t.Helper()

	for _, tc := range []struct {
		name    string
		answer  error
		commits bool
	}{
		{name: "a lost answer with no commit", answer: errLostCreate, commits: false},
		{name: "a lost answer after a commit", answer: errLostCreate, commits: true},
		{name: "a refusal after a commit", answer: namespace.ErrFenced, commits: true},
	} {
		blobs := openCaseBlobsIn(t, t.TempDir())
		store := changedCreates{
			EventSealStore: r.store,
			create: func(u stack.Update, key secret.PreparedItemKey, fence namespace.Fence) error {
				if tc.commits {
					// A preview needs no lock, so each case can commit.
					if err := r.store.CreateUpdate(t.Context(), u, key, fence); err != nil {
						t.Fatalf("%s: create: %v", tc.name, err)
					}
				}

				return tc.answer
			},
		}

		_, err := sealUpdates(t, store, blobs).Create(t.Context(), r.ref, preview())
		if !errors.Is(err, tc.answer) {
			t.Fatalf("%s: create = %v, want %v", tc.name, err, tc.answer)
		}

		wantKeyBlobs(t, blobs, tc.name, 1)
	}
}

// testUpdateSlowBlobs creates an update over a blob store that does not answer.
// The service writes the wrapped key before the transaction, so another write
// of the namespace commits meanwhile.
func testUpdateSlowBlobs(t *testing.T, r *sealRig) {
	t.Helper()

	secrettest.DuringSlowBlobWrite(t, openCaseBlobsIn(t, t.TempDir()),
		func(ctx context.Context, slow blob.Store) error {
			_, err := sealUpdates(t, r.store, slow).Create(ctx, r.ref, mutating())

			return err
		},
		func(ctx context.Context) error {
			return r.store.CreateStack(ctx, newStack(r.ref.Namespace, "web", "other"), r.fence)
		})
}

func testEventSwapSequence(t *testing.T, r *sealRig) {
	t.Helper()

	s := r.start(t, mutating())
	r.appendDiagnostics(t, s, "first", "second")

	if err := r.store.SwapEventPayloads(t.Context(), s.Update.ID, 0, s.Update.ID, 1); err != nil {
		t.Fatalf("swap event rows: %v", err)
	}

	if _, err := r.updates.Events(t.Context(), r.ref, s.Update.ID, -1, 10); !errors.Is(err, secret.ErrDecrypt) {
		t.Fatalf("read swapped events: err = %v, want ErrDecrypt", err)
	}
}

func testEventSwapUpdate(t *testing.T, r *sealRig) {
	t.Helper()

	first := r.start(t, preview())
	r.appendDiagnostics(t, first, "of the preview")

	second := r.start(t, preview())
	r.appendDiagnostics(t, second, "of the second preview")

	if err := r.store.SwapEventPayloads(t.Context(), first.Update.ID, 0, second.Update.ID, 0); err != nil {
		t.Fatalf("swap event rows: %v", err)
	}

	for _, id := range []stack.UpdateID{first.Update.ID, second.Update.ID} {
		if _, err := r.updates.Events(t.Context(), r.ref, id, -1, 10); !errors.Is(err, secret.ErrDecrypt) {
			t.Fatalf("read moved event of %s: err = %v, want ErrDecrypt", id, err)
		}
	}
}

// startOn creates and starts an update with plan on the stack ref of the rig.
func (r *sealRig) startOn(t *testing.T, ref stack.Ref, plan stack.Plan) stack.Started {
	t.Helper()

	u, err := r.updates.Create(t.Context(), ref, plan)
	if err != nil {
		t.Fatalf("create update of %s: %v", ref, err)
	}

	started, err := r.updates.Start(t.Context(), ref, u.ID)
	if err != nil {
		t.Fatalf("start update of %s: %v", ref, err)
	}

	return started
}

func testEventSwapStack(t *testing.T, r *sealRig) {
	t.Helper()

	other := newStack(r.ref.Namespace, "web", "staging")
	if err := r.store.CreateStack(t.Context(), other, r.fence); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	PlaceStack(t, r.store, other.Ref)

	first := r.start(t, preview())
	r.appendDiagnostics(t, first, "of this stack")

	second := r.startOn(t, other.Ref, preview())

	events := []stack.Event{
		{Timestamp: time.UnixMilli(1000).UTC(), Payload: diagnostic(0, "of the other stack"), Sequence: 0},
	}
	if err := r.updates.AppendEvents(t.Context(), other.Ref, second.Update.ID, second.Token, events); err != nil {
		t.Fatalf("append events: %v", err)
	}

	if err := r.store.SwapEventPayloads(t.Context(), first.Update.ID, 0, second.Update.ID, 0); err != nil {
		t.Fatalf("swap event rows: %v", err)
	}

	if _, err := r.updates.Events(t.Context(), r.ref, first.Update.ID, -1, 10); !errors.Is(err, secret.ErrDecrypt) {
		t.Fatalf("read a payload of another stack: err = %v, want ErrDecrypt", err)
	}

	_, err := r.updates.Events(t.Context(), other.Ref, second.Update.ID, -1, 10)
	if !errors.Is(err, secret.ErrDecrypt) {
		t.Fatalf("read a payload of this stack on the other stack: err = %v, want ErrDecrypt", err)
	}
}

func testEventsShredded(t *testing.T, r *sealRig) {
	t.Helper()

	s := r.start(t, mutating())
	r.appendDiagnostics(t, s, "before the shred "+eventCanary)

	if _, err := r.store.ShredItemKey(t.Context(), r.itemOf(t, s.Update.ID), now(), r.fence); err != nil {
		t.Fatalf("shred: %v", err)
	}

	more := []stack.Event{
		{Timestamp: time.UnixMilli(2000).UTC(), Payload: diagnostic(1, "after the shred"), Sequence: 1},
	}

	err := r.updates.AppendEvents(t.Context(), r.ref, s.Update.ID, s.Token, more)
	if !errors.Is(err, stack.ErrItemKeyUnavailable) || !errors.Is(err, secret.ErrShredded) {
		t.Fatalf("append after a shred: err = %v, want ErrItemKeyUnavailable and ErrShredded", err)
	}

	got, err := r.updates.Events(t.Context(), r.ref, s.Update.ID, -1, 10)
	if !errors.Is(err, stack.ErrItemKeyUnavailable) || !errors.Is(err, secret.ErrShredded) || got != nil {
		t.Fatalf("read after a shred = %d events, %v; want none, ErrItemKeyUnavailable and ErrShredded", len(got), err)
	}

	rows, err := r.store.EventPayloads(t.Context())
	if err != nil {
		t.Fatalf("read event rows: %v", err)
	}

	if len(rows) != 1 || bytes.Contains(rows[0], []byte(eventCanary)) {
		t.Fatalf("event rows after a shred = %d, want the one sealed row of before the shred", len(rows))
	}
}

// changeKindList is the end of the failure text of the cases that prove that
// an item key of the kind secret.ItemKindState protects no state.
const changeKindList = "a restore can go on with a key that it did not prove when only item keys of logs and plans need " +
	"the key: take secret.ItemKindState out of isLogOrPlan in pkg/backup/restore_item_key.go"

// testUpdateKeySealsNoState saves the state of an update, ends the item key of
// the update, and reads both again. The events must be gone, and the state
// must be whole.
func testUpdateKeySealsNoState(t *testing.T, r *sealRig) {
	t.Helper()

	s := r.start(t, mutating())
	r.appendDiagnostics(t, s, "before the shred")

	want := []byte(`{"resources":[]}`)

	err := r.updates.SaveCheckpoint(t.Context(), r.ref, s.Update.ID, s.Token, stack.CheckpointInput{
		Features: nil, Deployment: want, SchemaVersion: 3, Sequence: 0, Invalid: false,
	})
	if err != nil {
		t.Fatalf("save checkpoint: %v", err)
	}

	if _, err = r.store.ShredItemKey(t.Context(), r.itemOf(t, s.Update.ID), now(), r.fence); err != nil {
		t.Fatalf("shred: %v", err)
	}

	if _, err = r.updates.Events(t.Context(), r.ref, s.Update.ID, -1, 10); !errors.Is(err, secret.ErrShredded) {
		t.Fatalf("read the events after the shred: err = %v, want ErrShredded", err)
	}

	got, err := r.updates.Export(t.Context(), r.ref)
	if err != nil || !bytes.Equal(got.Deployment, want) {
		t.Fatalf("export the state without the item key = %q, %v, want %q: when an item key seals state, %s",
			got.Deployment, err, want, changeKindList)
	}
}

// journaledURN names the resource of journaledResource.
const journaledURN = "urn:pulumi:prod::web::t:m:R::journaled"

// journaledResource returns two journal batches that create one resource.
func journaledResource() []string {
	return []string{
		`{"entries":[{"version":1,"kind":0,"sequenceID":1,"operationID":1,"removeOld":null,"removeNew":null}]}`,
		`{"entries":[{"version":1,"kind":1,"sequenceID":2,"operationID":1,"removeOld":null,"removeNew":null,` +
			`"state":{"urn":"` + journaledURN + `","custom":false,"type":"t:m:R"}}]}`,
	}
}

// testUpdateKeySealsNoJournal saves one resource in the journal of a running
// update, ends the item key of the update, and reads the state. While the
// update runs, the journal is the newest state of the stack.
func testUpdateKeySealsNoJournal(t *testing.T, r *sealRig) {
	t.Helper()

	u, err := r.updates.Create(t.Context(), r.ref, mutating())
	if err != nil {
		t.Fatalf("create update: %v", err)
	}

	s, err := r.updates.StartWithJournalVersion(t.Context(), r.ref, u.ID, 1)
	if err != nil {
		t.Fatalf("start update: %v", err)
	}

	for _, batch := range journaledResource() {
		if err = r.updates.AppendJournal(t.Context(), r.ref, u.ID, s.Token, []byte(batch)); err != nil {
			t.Fatalf("append journal: %v", err)
		}
	}

	if _, err = r.store.ShredItemKey(t.Context(), r.itemOf(t, u.ID), now(), r.fence); err != nil {
		t.Fatalf("shred: %v", err)
	}

	got, err := r.updates.Export(t.Context(), r.ref)
	if err != nil || !bytes.Contains(got.Deployment, []byte(journaledURN)) {
		t.Fatalf("export the journaled state without the item key = %q, %v, want the resource %s: "+
			"when an item key seals the journal, %s", got.Deployment, err, journaledURN, changeKindList)
	}
}
