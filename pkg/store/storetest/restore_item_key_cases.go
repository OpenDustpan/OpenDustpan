package storetest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/pulumijournal"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/backup/blobguard/blobguardtest"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/stack/stacktest"
)

// restoreItemKeyCases are the cases of a restore of a backup whose
// key-encryption key wraps item keys and no data key. An item key that the
// server cannot open after the restore is lost history, so the restore needs
// the key of each record, whatever the manifest lists.
func restoreItemKeyCases() []restoreCase {
	return []restoreCase{
		{
			name: "a restore of a backup with item keys only succeeds with their key",
			test: testWorkerItemKeysOnly,
		},
		{
			name: "a restore of a backup with item keys only refuses another key and changes nothing",
			test: testWorkerItemKeysOnlyRefused,
		},
		{
			name: "a restore refuses the wrapper of an item key that the manifest leaves out",
			test: testWorkerManifestWithoutItemKey,
		},
		{
			name: "a restore refuses a key that does not open the item key blob of the backup",
			test: testWorkerItemKeyBlobOfAnotherKey,
		},
		{
			name: "a restore of a manifest that lists no wrapper succeeds with the key of the item keys",
			test: testWorkerManifestWithoutWrappers,
		},
		{
			name: "a restore whose stage did not store the wrapper IDs of the records is refused before maintenance mode",
			test: testWorkerStageWithoutRecordIDs,
		},
		{
			name: "a restore of the backup before a restore opens an item key that the backup holds",
			test: testWorkerPreBackupOpensHeldItemKey,
		},
		{
			name: "a restore of the backup before a restore names a key whose item keys are all damaged",
			test: testWorkerPreBackupNamesUnprovenKey,
		},
		{
			name: "a restore of the backup before a restore needs a data key that opens when all item keys are damaged",
			test: testWorkerPreBackupDamagedDataKey,
		},
		{
			name: "a restore with an unproven key keeps the journal of an update that has no stored version",
			test: testWorkerPreBackupKeepsJournal,
		},
		{
			name: "a restore refuses an item key blob that the backup neither holds nor lists as damaged",
			test: testWorkerPreBackupUnlistedItemKey,
		},
	}
}

// randomWrapper returns a built-in wrapper with a new random key.
func randomWrapper(t *testing.T) *secret.BuiltinWrapper {
	t.Helper()

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("key-encryption key: %v", err)
	}

	wrapper, err := secret.NewBuiltinWrapper(key)
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	return wrapper
}

// restoreWithKey runs a restore of the backup of the rig on a server that
// holds key, to its end.
func (r *workerRig) restoreWithKey(t *testing.T, key secret.Wrapper) backup.RestoreRecord {
	t.Helper()

	r.key = key
	a := r.service(
		t,
		workerService{owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	return r.driveToEnd(t, a, r.start(t, a, false, false))
}

// mustRefuseKeys proves that row failed because the server does not hold the
// key of each ID of missing: its text names each one and the setting of the
// key, and the live data and the maintenance mode are as before.
func (r *workerRig) mustRefuseKeys(t *testing.T, row backup.RestoreRecord, missing ...string) {
	t.Helper()

	if row.State != backup.RestoreFailed {
		t.Fatalf("restore = %q, want failed: the restored item keys do not open", row.State)
	}

	for _, want := range append(slices.Clone(missing), "DUSTPAN_KEY_ENCRYPTION_KEY") {
		if !strings.Contains(row.Error, want) {
			t.Errorf("restore error %q does not name %q", row.Error, want)
		}
	}

	r.mustUnchanged(t)
	mustState(t, r.st, maintenance.StateNormal)

	if areas := r.areasOf(t, row.ID); len(areas) != 0 {
		t.Errorf("staging areas of the refused restore = %v, want none", areas)
	}
}

// editManifest changes the manifest of the backup of the rig.
func (r *workerRig) editManifest(t *testing.T, edit func(m *backup.Manifest)) {
	t.Helper()

	key := manifestKey(t, r.target, r.backupID)

	var manifest backup.Manifest
	if err := json.Unmarshal(readBlob(t, r.target, key.String()), &manifest); err != nil {
		t.Fatalf("decode the manifest: %v", err)
	}

	edit(&manifest)

	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode the manifest: %v", err)
	}

	putBlob(t, r.target, key, data)
}

func testWorkerItemKeysOnly(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)

	if row := r.restoreWithKey(t, r.key); row.State != backup.RestoreSucceeded {
		t.Fatalf("restore with the key of the backup = %q (%s), want succeeded", row.State, row.Error)
	}

	r.mustOpenLive(t)
}

func testWorkerItemKeysOnlyRefused(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)
	id := r.key.ID()

	r.mustRefuseKeys(t, r.restoreWithKey(t, randomWrapper(t)), id)
	r.mustRefuseKeys(t, r.restoreWithKey(t, nil), id)
}

func testWorkerManifestWithoutItemKey(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	// The manifest lists no wrapper, as a backup of a PostgreSQL store with
	// item keys only did.
	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)
	id := r.key.ID()

	r.editManifest(t, func(m *backup.Manifest) { m.WrapperIDs = []string{} })
	r.mustRefuseKeys(t, r.restoreWithKey(t, randomWrapper(t)), id)
	r.mustRefuseKeys(t, r.restoreWithKey(t, nil), id)

	// The manifest lists the wrapper of the data key, and leaves out the
	// wrapper of an item key.
	r = newWorkerRigOf(t, newStore, seedDataAndItemKeys)

	other := randomWrapper(t)
	r.addItemKeyOf(t, other)
	r.editManifest(t, func(m *backup.Manifest) { m.WrapperIDs = []string{r.key.ID()} })
	held := r.key
	r.mustRefuseKeys(t, r.restoreWithKey(t, held), other.ID())

	// A server that holds neither key learns both at once.
	r.mustRefuseKeys(t, r.restoreWithKey(t, randomWrapper(t)), held.ID(), other.ID())
}

func testWorkerManifestWithoutWrappers(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)
	r.editManifest(t, func(m *backup.Manifest) { m.WrapperIDs = []string{} })

	if row := r.restoreWithKey(t, r.key); row.State != backup.RestoreSucceeded {
		t.Fatalf("restore with the key of the backup = %q (%s), want succeeded", row.State, row.Error)
	}

	r.mustOpenLive(t)
}

// earlierStage is the durable store of a server whose stage step stores the
// wrapper IDs of the manifest and not those of the staged records.
type earlierStage struct {
	durable.Store
	durable.StepCanceler

	t *testing.T
	// listed are the wrapper IDs of the manifest.
	listed []string
}

// RecordStep implements durable.Store. For the stage step it answers that the
// step is done, so that the runner reads the stored result, as it does on
// another instance.
func (s earlierStage) RecordStep(ctx context.Context, f durable.StepFence, result []byte) error {
	stage := f.Step == backup.RestoreStepStage
	if stage {
		result = s.earlierResult(result)
	}

	if err := s.Store.RecordStep(ctx, f, result); err != nil {
		return fmt.Errorf("record step: %w", err)
	}

	if stage {
		return durable.ErrStepDone
	}

	return nil
}

// earlierResult returns the stage result with the wrapper IDs of the manifest
// in place of those of the staged records.
func (s earlierStage) earlierResult(result []byte) []byte {
	var fields map[string]any
	if err := json.Unmarshal(result, &fields); err != nil || fields == nil {
		s.t.Errorf("decode the stage result: %v, want an object", err)

		return result
	}

	if _, ok := fields["recordWrapperIDs"]; !ok {
		s.t.Error("the stage result has no recordWrapperIDs")
	}

	delete(fields, "recordWrapperIDs")
	fields["wrapperIDs"] = s.listed

	data, err := json.Marshal(fields)
	if err != nil {
		s.t.Errorf("encode the stage result: %v", err)
	}

	return data
}

func testWorkerStageWithoutRecordIDs(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)

	canceler, ok := r.ops.(durable.StepCanceler)
	if !ok {
		t.Fatal("the durable store does not implement durable.StepCanceler")
	}

	// The refusal does not depend on the key or on the list of the manifest.
	for _, listed := range [][]string{{}, {r.key.ID()}} {
		a := r.service(t, workerService{
			owner: "instance-a", ops: earlierStage{Store: r.ops, StepCanceler: canceler, t: t, listed: listed},
			live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
		})

		row := r.driveToEnd(t, a, r.start(t, a, false, false))
		if row.State != backup.RestoreFailed || !strings.Contains(row.Error, "run opendustpan restore again") {
			t.Fatalf("restore with the listed wrappers %q = %q %q, want failed with the command that helps",
				listed, row.State, row.Error)
		}

		if row.PreBackupID != "" {
			t.Errorf("backup before the refused restore = %s, want none: the refusal comes before maintenance mode",
				row.PreBackupID)
		}

		r.mustUnchanged(t)
		mustState(t, r.st, maintenance.StateNormal)
	}
}

// mustOpenLive proves that the key of the rig opens the live item of the seed.
func (r *workerRig) mustOpenLive(t *testing.T) {
	t.Helper()

	sealer, _ := itemKeySealerOf(
		t, &ItemKeyBackupRig{Store: r.st, Backups: nil, Restores: nil, Live: r.live.Store}, r.key,
	)

	got, err := openAll(t, sealer, r.seed.liveRef, r.seed.binding, r.seed.sealedOfLive)
	if err != nil || !bytes.Equal(got, r.seed.plain) {
		t.Fatalf("open the restored content = %q, %v, want %q", got, err, r.seed.plain)
	}
}

// restoreAfterLoss deletes the live blob lost and restores the backup of the
// rig, so that the backup before that restore lists the blob as damaged. It
// makes that backup the backup of the rig.
func (r *workerRig) restoreAfterLoss(t *testing.T, lost blob.Key) {
	t.Helper()

	if err := r.live.Store.Delete(t.Context(), lost); err != nil {
		t.Fatalf("delete the live blob %s: %v", lost, err)
	}

	row := r.restoreWithKey(t, r.key)
	if row.State != backup.RestoreSucceeded {
		t.Fatalf("first restore = %q (%s), want succeeded", row.State, row.Error)
	}

	manifest, err := r.backups.ReadManifest(t.Context(), row.PreBackupID)
	if err != nil || len(manifest.Damaged) != 1 {
		t.Fatalf("damaged entries of backup %s = %+v, %v, want 1", row.PreBackupID, manifest.Damaged, err)
	}

	r.backupID = row.PreBackupID
}

func testWorkerPreBackupOpensHeldItemKey(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	// One of the two records is the first one of the table file. The case
	// loses each one in turn, so that it does not depend on the order.
	for lost := range 2 {
		r := newWorkerRigOf(t, newStore, seedItemKeysOnly)
		blobs := []blob.Key{r.seed.liveBlob, r.addItemKeyOf(t, r.key)}
		r.restoreAfterLoss(t, blobs[lost])

		row := r.restoreWithKey(t, r.key)
		if row.State != backup.RestoreSucceeded {
			t.Fatalf("restore of the backup before a restore = %q (%s), want succeeded", row.State, row.Error)
		}

		if row.DevReport == nil || row.DevReport.UnprovenKey != nil {
			t.Errorf("report = %+v, want no unproven key: the backup holds an item key that opens", row.DevReport)
		}
	}
}

func testWorkerPreBackupNamesUnprovenKey(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)
	r.restoreAfterLoss(t, r.seed.liveBlob)

	// Another key stays refused: only the ID of the key of the server matches.
	id := r.key
	if row := r.restoreWithKey(t, randomWrapper(t)); row.State != backup.RestoreFailed ||
		!strings.Contains(row.Error, id.ID()) {
		t.Fatalf("restore with another key = %q %q, want failed with the ID %s", row.State, row.Error, id.ID())
	}

	r.key = id
	r.mustCheckWithoutEvent(t)

	row := r.restoreWithKey(t, id)
	if row.State != backup.RestoreSucceeded {
		t.Fatalf("restore of the backup before a restore = %q (%s), want succeeded", row.State, row.Error)
	}

	want := backup.UnprovenKey{WrapperID: id.ID(), ItemKeys: 1}
	if row.DevReport == nil || row.DevReport.UnprovenKey == nil || *row.DevReport.UnprovenKey != want ||
		!slices.Contains(warningCodes(row), backup.WarnKeyNotProven) {
		t.Errorf("report = %+v with warnings %v, want the unproven key %+v", row.DevReport, warningCodes(row), want)
	}

	entry := "restore " + row.ID.String() + " did not check the key-encryption key " + strconv.Quote(id.ID())
	if n := r.restoreEntries(t, entry); n != 1 {
		t.Errorf("audit entries of the unproven key = %d, want 1", n)
	}
}

// mustCheckWithoutEvent runs a check-only restore with the key of the rig. Its
// report names the unproven key, and it stores no audit event: it changes no
// live data.
func (r *workerRig) mustCheckWithoutEvent(t *testing.T) {
	t.Helper()

	a := r.service(
		t,
		workerService{owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	row := r.driveToEnd(t, a, r.start(t, a, true, false))
	if row.State != backup.RestoreSucceeded || row.DevReport == nil || row.DevReport.UnprovenKey == nil {
		t.Fatalf("check-only restore = %q (%s) with the report %+v, want succeeded with an unproven key",
			row.State, row.Error, row.DevReport)
	}

	events, err := r.st.RestoreEvents(t.Context(), row.ID)
	if err != nil {
		t.Fatalf("read the audit events of the check-only restore: %v", err)
	}

	if len(events) != 0 {
		t.Errorf("audit events of the check-only restore = %q, want none", events)
	}
}

// testWorkerPreBackupDamagedDataKey loses the blob of each item key, so that
// only a data key can prove the key-encryption key. A data key that opens is
// enough. A data key or an installation data key that does not open refuses
// the restore: the server never goes on with a key that it could not prove
// when a record other than a log or a plan needs the key.
func testWorkerPreBackupDamagedDataKey(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedDataAndItemKeys)
	r.restoreAfterLoss(t, r.seed.liveBlob)

	// The wrapper has the ID of the key and other key bytes.
	held := r.key
	r.mustRefuseUnopened(t, renamedWrapper{Wrapper: randomWrapper(t), id: held.ID()})

	row := r.restoreWithKey(t, held)
	if row.State != backup.RestoreSucceeded || row.DevReport == nil || row.DevReport.UnprovenKey != nil {
		t.Fatalf("restore with a data key that opens = %q (%s) with the report %+v, want succeeded with a proven key",
			row.State, row.Error, row.DevReport)
	}

	garbage := bytes.Repeat([]byte{1}, 60)

	for name, damage := range map[string]func(r *workerRig) error{
		"data key": func(r *workerRig) error {
			ns, err := r.st.GetNamespace(t.Context(), "acme")
			if err != nil {
				return fmt.Errorf("get namespace acme: %w", err)
			}

			_, err = r.st.CreateKey(t.Context(), secret.WrappedKey{
				CreatedAt: now(), Scope: r.seed.liveRef.Scope, WrapperID: r.key.ID(), Ciphertext: garbage,
			}, ns.Fence())
			if err != nil {
				return fmt.Errorf("create a damaged data key: %w", err)
			}

			return nil
		},
		"installation data key": func(r *workerRig) error {
			keys, ok := r.st.(secret.InstallationKeyStore)
			if !ok {
				return errNoInstallationKeys
			}

			_, err := keys.CreateInstallationKey(t.Context(), secret.WrappedKey{
				CreatedAt: now(), Scope: secret.Scope{Namespace: "", ID: installationKeyScope}, WrapperID: r.key.ID(),
				Ciphertext: garbage,
			})
			if err != nil {
				return fmt.Errorf("create a damaged installation data key: %w", err)
			}

			return nil
		},
	} {
		// The key goes into the live store after the backup of the rig, so only
		// the backup before the first restore holds it.
		r := newWorkerRigOf(t, newStore, seedItemKeysOnly)
		if err := damage(r); err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		r.restoreAfterLoss(t, r.seed.liveBlob)
		r.mustRefuseUnopened(t, r.key)
	}
}

// testWorkerPreBackupKeepsJournal makes a backup before a restore that holds a
// running update: its journal is the only record of a created resource, and the
// blob of its item key, the only key of the backup, is damaged. The restore
// goes on with a key that nothing proves, so the case proves that no
// state needs the key: the journal is whole after the restore, and the cancel
// of the update stores it as a version.
func testWorkerPreBackupKeepsJournal(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)
	run := r.runJournaledUpdate(t)

	// The backup before a restore accepts one missing blob in a small store, so
	// the item key of the update is the only one.
	ns, err := r.st.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace acme: %v", err)
	}

	if _, err = r.st.ShredItemKey(t.Context(), r.seed.liveRef, now(), ns.Fence()); err != nil {
		t.Fatalf("shred the seeded item key: %v", err)
	}

	if err = r.live.Store.Delete(t.Context(), run.keyBlob); err != nil {
		t.Fatalf("delete the item key blob %s: %v", run.keyBlob, err)
	}

	r.restoreAwayJournal(t, run)

	row := r.restoreWithKey(t, r.key)
	if row.State != backup.RestoreSucceeded || row.DevReport == nil || row.DevReport.UnprovenKey == nil ||
		row.DevReport.UnprovenKey.ItemKeys != 1 {
		t.Fatalf("restore of the backup before a restore = %q (%s) with the report %+v, "+
			"want succeeded with one item key that nothing proves", row.State, row.Error, row.DevReport)
	}

	run.requireJournaledState(t, "after the restore")

	if _, err = run.updates.Cancel(t.Context(), run.ref, run.update); err != nil {
		t.Fatalf("cancel update %s: %v", run.update, err)
	}

	run.requireJournaledState(t, "after the cancel")
}

// journaledRun is a running update whose journal is the only record of the
// resource journaledURN.
type journaledRun struct {
	updates *stack.Updates
	keyBlob blob.Key
	update  stack.UpdateID
	ref     stack.Ref
}

// requireJournaledState proves that the state of the stack holds the resource
// of the journal.
func (j journaledRun) requireJournaledState(t *testing.T, when string) {
	t.Helper()

	got, err := j.updates.Export(t.Context(), j.ref)
	if err != nil || !bytes.Contains(got.Deployment, []byte(journaledURN)) {
		t.Fatalf("export the state of update %s %s = %q, %v, want the resource %s: "+
			"when an item key seals the journal, %s", j.update, when, got.Deployment, err, journaledURN, changeKindList)
	}
}

// restoreAwayJournal restores the seeded backup, which has no update, and
// selects the backup that the restore made before it.
func (r *workerRig) restoreAwayJournal(t *testing.T, run journaledRun) {
	t.Helper()

	a := r.service(
		t,
		workerService{owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	first := r.driveToEnd(t, a, r.start(t, a, false, true))
	if first.State != backup.RestoreSucceeded {
		t.Fatalf("first restore = %q (%s), want succeeded", first.State, first.Error)
	}

	if _, err := run.updates.Get(t.Context(), run.ref, run.update); err == nil {
		t.Fatal("the update is there after the first restore, so the case proves nothing")
	}

	r.backupID = first.PreBackupID
}

// runJournaledUpdate starts an update in the live store of the rig and stores a
// resource in its journal.
func (r *workerRig) runJournaledUpdate(t *testing.T) journaledRun {
	t.Helper()

	ns, err := r.st.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace acme: %v", err)
	}

	st := newStack(ns.Name, "web", "prod")
	if err = r.st.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	PlaceStack(t, r.st, st.Ref)

	sealer, keyBlobs := itemKeySealerOf(
		t, &ItemKeyBackupRig{Store: r.st, Backups: nil, Restores: nil, Live: r.live.Store}, r.key,
	)

	nsSvc, err := namespace.NewService(namespace.Config{Store: r.st, Now: nil, Installation: "local"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	refusals := stacktest.NewRefusals()

	journal, err := stack.NewJournalEntries(r.live.Store, r.st, pulumijournal.Verifier{}, 1<<20, refusals)
	if err != nil {
		t.Fatalf("journal writer: %v", err)
	}

	updates, err := stack.NewUpdates(stack.UpdatesConfig{
		SupersededGrace: nil,
		JobWrites:       nil,
		CheckpointSweep: stacktest.CheckpointSweep(t),
		Membership:      stacktest.PlacedAll(),
		Sealer:          sealer, BlobGuard: blobguardtest.None{}, ManualLocks: nil, Updates: r.st,
		Tokens: nil, Checkpoints: r.st, Events: r.st, Namespaces: nsSvc, Stacks: r.st,
		Blobs: r.live.Store, Refusals: refusals, Now: nil, Logger: nil,
		MaxCheckpointBytes: 0, Journal: journal, Replayer: pulumijournal.NewReplayer(time.Now, ""),
		OnDeleteWait: nil,
	})
	if err != nil {
		t.Fatalf("update service: %v", err)
	}

	u, err := updates.Create(t.Context(), st.Ref, mutating())
	if err != nil {
		t.Fatalf("create update: %v", err)
	}

	started, err := updates.StartWithJournalVersion(t.Context(), st.Ref, u.ID, 1)
	if err != nil {
		t.Fatalf("start update: %v", err)
	}

	for _, batch := range journaledResource() {
		if err = updates.AppendJournal(t.Context(), st.Ref, u.ID, started.Token, []byte(batch)); err != nil {
			t.Fatalf("append journal: %v", err)
		}
	}

	item, err := stack.UpdateItem(ns.Name, st.ID, u.ID)
	if err != nil {
		t.Fatalf("item of update %s: %v", u.ID, err)
	}

	record, err := r.st.GetItemKey(t.Context(), item)
	if err != nil {
		t.Fatalf("item key of update %s: %v", u.ID, err)
	}

	return journaledRun{
		updates: updates, keyBlob: itemKeyBlobKey(t, keyBlobs, ns.ID, record), update: u.ID, ref: st.Ref,
	}
}

// errNoInstallationKeys reports a store with no installation data keys.
var errNoInstallationKeys = errors.New("the store does not implement secret.InstallationKeyStore")

// mustRefuseUnopened proves that a restore with key fails before the backup
// before it, and that its report names no unproven key.
func (r *workerRig) mustRefuseUnopened(t *testing.T, key secret.Wrapper) {
	t.Helper()

	row := r.restoreWithKey(t, key)
	if row.State != backup.RestoreFailed || row.PreBackupID != "" ||
		!strings.Contains(row.Error, "DUSTPAN_KEY_ENCRYPTION_KEY") {
		t.Fatalf("restore with a data key that does not open = %q %q with the backup %q before it, "+
			"want failed before the backup", row.State, row.Error, row.PreBackupID)
	}

	if row.DevReport != nil && row.DevReport.UnprovenKey != nil {
		t.Errorf("the refused restore names the unproven key %+v, want none", row.DevReport.UnprovenKey)
	}

	mustState(t, r.st, maintenance.StateNormal)
}

func testWorkerPreBackupUnlistedItemKey(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)
	r.restoreAfterLoss(t, r.seed.liveBlob)
	r.editManifest(t, func(m *backup.Manifest) { m.Damaged = nil })

	if row := r.restoreWithKey(t, r.key); row.State != backup.RestoreFailed || row.PreBackupID != "" {
		t.Fatalf("restore of a backup with an item key blob that no list names = %q with the backup %q before it, "+
			"want failed before the backup", row.State, row.PreBackupID)
	}
}

func testWorkerItemKeyBlobOfAnotherKey(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRigOf(t, newStore, seedItemKeysOnly)

	// The wrapper has the ID of the key and other key bytes.
	held := r.key
	r.mustRefuseKeys(t, r.restoreWithKey(t, renamedWrapper{Wrapper: randomWrapper(t), id: held.ID()}))

	// A manifest that names no ID does not turn the check of the records off.
	r.editManifest(t, func(m *backup.Manifest) { m.WrapperIDs = []string{} })
	r.mustRefuseKeys(t, r.restoreWithKey(t, renamedWrapper{Wrapper: randomWrapper(t), id: held.ID()}))
}

// renamedWrapper is a wrapper that gives the ID of another one.
type renamedWrapper struct {
	secret.Wrapper

	id string
}

// ID implements secret.Wrapper.
func (w renamedWrapper) ID() string { return w.id }

// addItemKeyOf makes an item key of wrapper in the live store of the rig, takes
// the backup of the rig again, and returns the key of the live blob.
func (r *workerRig) addItemKeyOf(t *testing.T, wrapper secret.Wrapper) blob.Key {
	t.Helper()

	source := &ItemKeyBackupRig{Store: r.st, Backups: nil, Restores: nil, Live: r.live.Store}

	ns, err := r.st.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace acme: %v", err)
	}

	sealer, blobs := itemKeySealerOf(t, source, wrapper)
	made := newItemKeyIn(t, source, sealer, ns, mustItemRef(t, r.seed.liveRef.Scope, "pln-other"))
	r.takeBackup(t)

	return itemKeyBlobKey(t, blobs, ns.ID, made)
}
