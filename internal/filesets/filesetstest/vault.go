package filesetstest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/filesets"
	"opendustpan.org/opendustpan/internal/source/fileset"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

var errInjected = errors.New("injected failure")

// RunVault runs the cases of the vault over an adapter: the seal, the blobs and
// the purge.
func RunVault(t *testing.T, newFixture Factory) {
	t.Helper()

	run(t, newFixture, map[string]func(*testing.T, *world){
		"round trip":                     vaultRoundTrip,
		"no plain text is stored":        vaultSealed,
		"second put":                     vaultSecondPut,
		"put after a crash":              vaultCrash,
		"TestTarSwap":                    vaultTarSwap,
		"changed tar file":               vaultChangedTar,
		"tar file that does not match":   vaultWrongTar,
		"changed record":                 vaultChangedRecord,
		"manifest of another digest":     vaultWrongManifest,
		"commit with an unknown outcome": vaultUnknownCommit,
		"refused commit":                 vaultRefusedCommit,
		"fences":                         vaultFences,
		"redacted file set":              vaultRedacted,
		"purge of a unit":                vaultPurge,
		"purge while a backup runs":      vaultPurgeWaits,
		"hostile purges":                 vaultPurgeHostile,
	})
}

func redactedAt() time.Time { return now().Add(time.Hour) }

func redaction(rec filesets.Record) history.Redaction {
	return history.Redaction{
		At: redactedAt(), Item: rec.Ref.Item(), ID: history.NewRedactionID(),
		By: history.Actor{Subject: uploader, TokenID: "tok-1", JobID: ""}, Reason: "a password in a file",
		Cause: history.CauseRequest, ItemKey: rec.ItemKey, AuditHash: "", Blobs: nil, Targets: nil,
	}
}

func redactEntry(rec filesets.Record) audit.Entry {
	unit := rec.Ref.Unit

	return audit.Entry{
		At: time.Time{}, Namespace: unit.Namespace, Subject: uploader, IDPSubject: "", TokenID: "tok-1",
		Action: "unit:redact", Object: unit.Tool + ":" + unit.Namespace.String() + "/" + unit.ID,
		Version: rec.Ref.Item().Item, ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "",
		ObjectID: unit.ID, PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "",
		Reason: "a password in a file", Origin: nil,
	}
}

func vaultRoundTrip(t *testing.T, w *world) {
	t.Helper()

	u := convert(t, planSecret)
	rec := w.mustPut(t, w.unit(unitOne), u)

	set, r, err := w.vault.Open(t.Context(), rec.Ref, fileset.DefaultLimits())
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	raw, err := io.ReadAll(r)
	if err = errors.Join(err, r.Close()); err != nil || !bytes.Equal(raw, u.tar) {
		t.Errorf("tar file = %d bytes, %v, want the %d uploaded bytes", len(raw), err, len(u.tar))
	}

	if set.Digest() != u.set.Digest() || rec.CreatedBy != uploader || !rec.CreatedAt.Equal(now()) {
		t.Errorf("file set %s by %q at %s, want %s", set.Digest(), rec.CreatedBy, rec.CreatedAt, u.set.Digest())
	}

	// The backup copies the sealed bytes, so the record holds their size.
	if sealed := w.raw(t, w.key(t, rec)); int64(len(sealed)) != rec.Stored.Digest.Size {
		t.Errorf("stored size = %d, want %d", rec.Stored.Digest.Size, len(sealed))
	}
}

func vaultSealed(t *testing.T, w *world) {
	t.Helper()

	rec := w.mustPut(t, w.unit(unitOne), convert(t, planSecret))

	for what, raw := range map[string][]byte{"tar file": w.raw(t, w.key(t, rec)), "manifest": rec.Manifest} {
		if bytes.Contains(raw, []byte("hunter2")) || bytes.Contains(raw, []byte(mainFile)) {
			t.Errorf("the stored %s has plain text", what)
		}
	}
}

func vaultSecondPut(t *testing.T, w *world) {
	t.Helper()

	u := convert(t, planSecret)
	first := w.mustPut(t, w.unit(unitOne), u)
	again := w.mustPut(t, w.unit(unitOne), u)
	other := w.mustPut(t, w.unit(unitTwo), u)

	if again.Stored != first.Stored {
		t.Errorf("second put stored %+v, want the first %+v", again.Stored, first.Stored)
	}

	if other.ItemKey == first.ItemKey || other.Stored.Attempt == first.Stored.Attempt {
		t.Error("two units share the key or the tar file of a file set")
	}

	if keys := w.tarKeys(t); len(keys) != 2 {
		t.Errorf("tar files = %q, want one for each unit", keys)
	}
}

// commitStore changes the commit of a store.
type commitStore struct {
	filesets.Store

	commit func(filesets.Stored) (filesets.Record, error)
}

func (s commitStore) Commit(
	_ context.Context, _ filesets.Ref, stored filesets.Stored, _ namespace.Fence,
) (filesets.Record, error) {
	return s.commit(stored)
}

// vaultCrash stops a put after its tar file. The next put of the same files
// ends it, and it uses the item key of the record.
func vaultCrash(t *testing.T, w *world) {
	t.Helper()

	u := convert(t, planSecret)
	w.putWithCommit(t, u, errInjected)

	_, err := w.read(t.Context(), filesets.Ref{Unit: w.unit(unitOne), Digest: u.set.Digest()})
	wantErr(t, "read of a file set that did not end", err, filesets.ErrNotFound)

	rec := w.mustPut(t, w.unit(unitOne), u)

	if raw, readErr := w.read(t.Context(), rec.Ref); readErr != nil || !bytes.Equal(raw, u.tar) {
		t.Errorf("read after the second put: %v", readErr)
	}
}

// putWithCommit puts u in unitOne with a store whose commit fails with fail.
func (w *world) putWithCommit(t *testing.T, u upload, fail error) {
	t.Helper()

	v := w.vaultOver(t, w.blobs, commitStore{
		Store: w.Store, commit: func(filesets.Stored) (filesets.Record, error) { return filesets.Record{}, fail },
	})

	_, err := v.Put(t.Context(), u.put(w.unit(unitOne)), w.acme.Fence())
	wantErr(t, "put with a failed commit", err, fail)
}

// vaultUnknownCommit keeps the tar file when the outcome of the commit is not
// known: the database can hold its name.
func vaultUnknownCommit(t *testing.T, w *world) {
	t.Helper()
	w.putWithCommit(t, convert(t, planSecret), errInjected)

	if keys := w.tarKeys(t); len(keys) != 1 {
		t.Errorf("tar files = %q, want the one of the put", keys)
	}
}

func vaultRefusedCommit(t *testing.T, w *world) {
	t.Helper()

	for _, refusal := range []error{
		namespace.ErrFenced, filesets.ErrNotFound, filesets.ErrInvalid, history.ErrRedacted,
	} {
		w.putWithCommit(t, convert(t, planSecret), refusal)

		if keys := w.tarKeys(t); len(keys) != 0 {
			t.Errorf("tar files after %v = %q, want none", refusal, keys)
		}
	}

	// Another writer committed first: its record comes back, and the tar file
	// of this put goes.
	u := convert(t, planSecret)
	first := w.mustPut(t, w.unit(unitTwo), u)

	v := w.vaultOver(t, w.blobs, commitStore{
		Store: w.Store, commit: func(filesets.Stored) (filesets.Record, error) { return first, nil },
	})

	got, err := v.Put(t.Context(), u.put(w.unit(unitOne)), w.acme.Fence())
	if err != nil || got.Stored != first.Stored {
		t.Errorf("put after another commit = %+v, %v, want %+v", got.Stored, err, first.Stored)
	}

	if keys := w.tarKeys(t); len(keys) != 1 || keys[0] != w.key(t, first).String() {
		t.Errorf("tar files = %q, want only the first", keys)
	}
}

// vaultTarSwap puts the sealed bytes of one tar file under the name of another.
// A writer of the blob store can do this, and no digest of the store sees it.
func vaultTarSwap(t *testing.T, w *world) {
	t.Helper()

	target := w.mustPut(t, w.unit(unitOne), convert(t, planSecret))
	good := w.raw(t, w.key(t, target))

	sameUnit := w.mustPut(t, w.unit(unitOne), convert(t, "other = 1"))
	sameFiles := w.mustPut(t, w.unit(unitTwo), convert(t, planSecret))

	// The same item under the same item key, sealed for another blob name. Only
	// the binding of the name stops it.
	moved := target
	moved.Stored.Attempt = filesets.NewAttempt()

	keyRef, err := target.Ref.Item().KeyRef()
	if err != nil {
		t.Fatalf("key ref: %v", err)
	}

	for name, from := range map[string]blob.Key{
		"another file set of the unit": w.key(t, sameUnit),
		"same files of another unit":   w.key(t, sameFiles),
	} {
		w.replace(t, w.key(t, target), w.raw(t, from))

		_, err = w.read(t.Context(), target.Ref)
		wantErr(t, name, err, secret.ErrDecrypt)
	}

	w.replace(t, w.key(t, moved), good)

	v := w.vaultOver(t, w.blobs, getStore{Store: w.Store, rec: moved})

	_, r, err := v.Open(t.Context(), target.Ref, fileset.DefaultLimits())
	if err == nil {
		_, err = io.ReadAll(r)
		err = errors.Join(err, r.Close())
	}

	wantErr(t, "another write of the same file set, key "+keyRef.Item, err, secret.ErrDecrypt)
}

func (w *world) replace(t *testing.T, key blob.Key, raw []byte) {
	t.Helper()

	if err := w.blobs.Delete(t.Context(), key); err != nil {
		t.Fatalf("delete blob: %v", err)
	}

	if err := w.blobs.Put(t.Context(), key, bytes.NewReader(raw)); err != nil {
		t.Fatalf("replace blob: %v", err)
	}
}

// getStore answers one record for each read.
type getStore struct {
	filesets.Store

	rec filesets.Record
}

func (s getStore) Get(context.Context, filesets.Ref) (filesets.Record, error) { return s.rec, nil }

func vaultChangedTar(t *testing.T, w *world) {
	t.Helper()

	rec := w.mustPut(t, w.unit(unitOne), convert(t, planSecret))
	key := w.key(t, rec)
	good := w.raw(t, key)

	flipped := bytes.Clone(good)
	flipped[len(flipped)/2] ^= 1

	for name, raw := range map[string][]byte{"one bit": flipped, "cut": good[:len(good)-1], "empty": {}} {
		w.replace(t, key, raw)

		if _, err := w.read(t.Context(), rec.Ref); err == nil {
			t.Errorf("%s: the changed tar file opens", name)
		}
	}

	if err := w.blobs.Delete(t.Context(), key); err != nil {
		t.Fatalf("delete blob: %v", err)
	}

	_, err := w.read(t.Context(), rec.Ref)
	wantErr(t, "missing tar file", err, blob.ErrNotFound)
}

func vaultWrongTar(t *testing.T, w *world) {
	t.Helper()

	u := convert(t, planSecret)
	other := bytes.Clone(u.tar)
	other[0] ^= 1

	for name, raw := range map[string][]byte{
		"another byte": other, "short": u.tar[:len(u.tar)-1], "long": append(bytes.Clone(u.tar), 0), "empty": nil,
	} {
		p := u.put(w.unit(unitOne))
		p.Tar = bytes.NewReader(raw)

		_, err := w.vault.Put(t.Context(), p, w.acme.Fence())
		wantErr(t, name, err, filesets.ErrCorrupt)
	}

	if keys := w.tarKeys(t); len(keys) != 0 {
		t.Errorf("tar files after the refused puts = %q, want none", keys)
	}
}

// vaultChangedRecord opens records that a writer of the database changed.
func vaultChangedRecord(t *testing.T, w *world) {
	t.Helper()

	rec := w.mustPut(t, w.unit(unitOne), convert(t, planSecret))
	other := w.mustPut(t, w.unit(unitOne), convert(t, "other = 1"))
	twin := w.mustPut(t, w.unit(unitTwo), convert(t, planSecret))

	for name, test := range map[string]struct {
		change func(*filesets.Record)
		want   error
	}{
		"manifest of another file set": {func(r *filesets.Record) { r.Manifest = other.Manifest }, secret.ErrDecrypt},
		"manifest of another unit":     {func(r *filesets.Record) { r.Manifest = twin.Manifest }, secret.ErrDecrypt},
		"hash of the tar file":         {func(r *filesets.Record) { r.Tar.SHA256 = hashA }, filesets.ErrCorrupt},
		"size of the tar file":         {func(r *filesets.Record) { r.Tar.Size++ }, filesets.ErrCorrupt},
		"name of the tar file": {func(r *filesets.Record) {
			r.Stored.Attempt = "../" + other.Stored.Attempt
		}, filesets.ErrInvalid},
		"redacted": {func(r *filesets.Record) { r.RedactedAt = now() }, history.ErrRedacted},
	} {
		changed := rec
		test.change(&changed)

		v := w.vaultOver(t, w.blobs, getStore{Store: w.Store, rec: changed})

		_, r, err := v.Open(t.Context(), rec.Ref, fileset.DefaultLimits())
		wantErr(t, name, err, test.want)

		if r != nil {
			t.Errorf("%s: a refused open gave a reader", name)
		}
	}
}

// plainSealer answers one manifest for each open, as a broken seal would.
type plainSealer struct {
	filesets.ManifestSealer

	manifest []byte
}

func (s plainSealer) OpenStream(context.Context, secret.Scope, []byte, io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(s.manifest)), nil
}

// vaultWrongManifest opens a file set whose manifest is that of another one with
// the same tar file. Only the digest tells them apart.
func vaultWrongManifest(t *testing.T, w *world) {
	t.Helper()

	rec := w.mustPut(t, w.unit(unitOne), convert(t, planSecret))
	other := convertAs(t, planSecret, "2")

	if other.set.Digest() == rec.Ref.Digest || other.set.TarSHA256() != rec.Tar.SHA256 {
		t.Fatal("the two file sets do not differ in the digest only")
	}

	w.sealer = plainSealer{ManifestSealer: nil, manifest: other.set.Manifest()}

	_, _, err := w.vaultOver(t, w.blobs, w.Store).Open(t.Context(), rec.Ref, fileset.DefaultLimits())
	wantErr(t, "open", err, filesets.ErrCorrupt)
}

func vaultFences(t *testing.T, w *world) {
	t.Helper()

	u := convert(t, planSecret)
	stale := w.acme.Fence()
	stale.FailoverVersion++

	// The store below answers each call, so only the vault refuses.
	v := w.vaultOver(t, w.blobs, openStore{Store: nil})

	for name, fence := range map[string]namespace.Fence{"stale": stale, "another namespace": w.other.Fence()} {
		_, err := v.Put(t.Context(), u.put(w.unit(unitOne)), fence)
		wantErr(t, "put, "+name, err, namespace.ErrFenced)

		ref := filesets.Ref{Unit: w.unit(unitOne), Digest: u.set.Digest()}

		var (
			r history.Redaction
			e audit.Entry
		)

		r.Item = ref.Item()

		_, err = v.Redact(t.Context(), r, nil, e, fence)
		wantErr(t, "redact, "+name, err, namespace.ErrFenced)
	}

	if keys := w.tarKeys(t); len(keys) != 0 {
		t.Errorf("tar files after the refused puts = %q, want none", keys)
	}
}

// openStore accepts each write.
type openStore struct{ filesets.Store }

func (openStore) Reserve(_ context.Context, r filesets.Reserve, _ namespace.Fence) (filesets.Record, error) {
	var rec filesets.Record

	rec.Ref, rec.Tar = r.Ref, r.Tar

	return rec, nil
}

func (openStore) Get(context.Context, filesets.Ref) (filesets.Record, error) {
	return filesets.Record{}, filesets.ErrNotFound
}

func (openStore) RedactItem(
	context.Context, history.Redaction, []string, audit.Entry, namespace.Fence,
) (history.Redaction, error) {
	var r history.Redaction

	return r, nil
}

func vaultRedacted(t *testing.T, w *world) {
	t.Helper()

	u := convert(t, planSecret)
	rec := w.mustPut(t, w.unit(unitOne), u)
	twin := w.mustPut(t, w.unit(unitTwo), u)

	stored, err := w.vault.Redact(t.Context(), redaction(rec), nil, redactEntry(rec), w.acme.Fence())
	if err != nil {
		t.Fatalf("redact: %v", err)
	}

	if len(stored.Blobs) != 1 || stored.Blobs[0] != w.key(t, rec) {
		t.Errorf("blobs of the redaction = %q, want the tar file", stored.Blobs)
	}

	_, err = w.read(t.Context(), rec.Ref)
	wantErr(t, "read", err, history.ErrRedacted)

	// The record says that it is not redacted: the shredded key still stops it.
	unmarked := rec
	v := w.vaultOver(t, w.blobs, getStore{Store: w.Store, rec: unmarked})

	_, _, err = v.Open(t.Context(), rec.Ref, fileset.DefaultLimits())
	wantErr(t, "read with a record that lost its mark", err, secret.ErrShredded)

	_, err = w.vault.Put(t.Context(), u.put(w.unit(unitOne)), w.acme.Fence())
	wantErr(t, "put of a redacted file set", err, history.ErrRedacted)

	if _, err = w.read(t.Context(), twin.Ref); err != nil {
		t.Errorf("the same files of another unit do not open: %v", err)
	}
}

func vaultPurge(t *testing.T, w *world) {
	t.Helper()

	w.mustPut(t, w.unit(unitOne), convert(t, planSecret))
	w.mustPut(t, w.unit(unitOne), convert(t, "other = 1"))
	kept := w.mustPut(t, w.unit(unitTwo), convert(t, planSecret))

	// A blob of an unexpected form goes too. A unit whose ID starts with the ID
	// of the purged unit keeps its blobs.
	dir := "namespaces/" + w.acme.ID.String() + "/file-sets/" + tofu + "/"
	near := blob.Key(dir + unitOne + "x/file")

	for _, key := range []blob.Key{blob.Key(dir + unitOne + "/strange/part"), near} {
		if err := w.blobs.Put(t.Context(), key, strings.NewReader("x")); err != nil {
			t.Fatalf("put blob: %v", err)
		}
	}

	if err := w.purger.DeleteUnit(t.Context(), w.acme.ID, tofu, unitOne); err != nil {
		t.Fatalf("purge: %v", err)
	}

	keys := w.tarKeys(t)
	if len(keys) != 2 || !contains(keys, near) || !contains(keys, w.key(t, kept)) {
		t.Errorf("tar files after the purge = %q, want those of the other units", keys)
	}
}

func contains(keys []string, key blob.Key) bool {
	for _, k := range keys {
		if k == key.String() {
			return true
		}
	}

	return false
}

// busyLeases refuses each lease because a backup runs.
type busyLeases struct{ blobguard.Leases }

func (busyLeases) TakeLease(context.Context, string, time.Duration) (blobguard.Work, bool, error) {
	return blobguard.Work{Kind: blobguard.Backup, ID: "bkp-1"}, true, nil
}

func (w *world) purgerWith(t *testing.T, guard blobguard.Leases, blobs blob.Store) *filesets.Purger {
	t.Helper()

	p, err := filesets.NewPurger(filesets.PurgerConfig{
		Blobs: blobs, Refusals: w.refused, Guard: guard, Now: time.Now, Logger: discard(), OnWait: nil,
	})
	if err != nil {
		t.Fatalf("purger: %v", err)
	}

	return p
}

func vaultPurgeWaits(t *testing.T, w *world) {
	t.Helper()
	w.mustPut(t, w.unit(unitOne), convert(t, planSecret))

	for name, test := range map[string]struct {
		guard blobguard.Leases
		want  error
	}{
		"backup": {busyLeases{Leases: nil}, blobguard.ErrWait}, "no guard": {nil, blobguard.ErrNoWatch},
	} {
		err := w.purgerWith(t, test.guard, w.blobs).DeleteUnit(t.Context(), w.acme.ID, tofu, unitOne)
		wantErr(t, name, err, test.want)
	}

	if keys := w.tarKeys(t); len(keys) != 1 {
		t.Errorf("tar files = %q, want the one of the unit", keys)
	}
}

// listStore answers one key for each list, whatever the directory is.
type listStore struct {
	blob.Store

	key blob.Key
}

func (s listStore) ListPage(context.Context, blob.PageRequest) (blob.Page, error) {
	return blob.Page{Objects: []blob.Object{{ModifiedAt: time.Time{}, Key: s.key}}, Next: ""}, nil
}

func vaultPurgeHostile(t *testing.T, w *world) {
	t.Helper()

	rec := w.mustPut(t, w.unit(unitTwo), convert(t, planSecret))

	for name, test := range map[string]struct{ tool, unit string }{
		"no unit": {tofu, ""}, "parent": {tofu, ".."}, "no tool": {"", unitTwo}, "path in the tool": {"a/b", unitTwo},
		"path in the unit": {tofu, unitTwo + "/.."},
	} {
		err := w.purger.DeleteUnit(t.Context(), w.acme.ID, test.tool, test.unit)
		wantErr(t, name, err, filesets.ErrInvalid)
	}

	if err := w.purger.DeleteUnit(t.Context(), "", tofu, unitTwo); err == nil {
		t.Error("a purge with no namespace is accepted")
	}

	// A list that answers the blob of another unit, or of another namespace.
	faulty := w.purgerWith(t, w.b, listStore{Store: w.blobs, key: w.key(t, rec)})
	if err := faulty.DeleteUnit(t.Context(), w.acme.ID, tofu, unitOne); err == nil || w.refused.n != 1 {
		t.Errorf("blob of another unit: %v with %d refusals, want an error and 1", err, w.refused.n)
	}

	err := faulty.DeleteUnit(t.Context(), w.other.ID, tofu, unitOne)
	wantErr(t, "blob of another namespace", err, blob.ErrOutOfScope)

	if w.refused.n != 2 {
		t.Errorf("refusals = %d, want 2", w.refused.n)
	}

	if _, err = w.read(t.Context(), rec.Ref); err != nil {
		t.Errorf("the file set of the other unit does not open: %v", err)
	}
}
