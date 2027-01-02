package filesetstest

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/filesets"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
)

const (
	hashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hashB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	writers = 8
)

// RunStore runs the conformance suite of filesets.Store. The hostile cases send
// their input straight to the store, as if no caller did a check.
func RunStore(t *testing.T, newFixture Factory) {
	t.Helper()

	run(t, newFixture, map[string]func(*testing.T, *world){
		"round trip":                         storeRoundTrip,
		"TestNextUnredacted":                 nextUnredacted,
		"hostile reserves":                   storeHostileReserve,
		"hostile commits":                    storeHostileCommit,
		"first manifest stays":               storeSecondReserve,
		"first commit stays":                 storeSecondCommit,
		"parallel commits":                   storeParallelCommits,
		"failed item key":                    storeFailedKey,
		"unit that is not live":              storeNoUnit,
		"stale fence":                        storeStaleFence,
		"fence of another namespace":         storeOtherFence,
		"file set of another unit":           storeOtherUnit,
		"commit with no reserve":             storeCommitMissing,
		"hostile redactions":                 storeHostileRedact,
		"redacted file set refuses a commit": storeRedacted,
	})
}

func run(t *testing.T, newFixture Factory, cases map[string]func(*testing.T, *world)) {
	t.Helper()

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, newWorld(t, newFixture(t)))
		})
	}
}

func (w *world) ref(unit, hash string) filesets.Ref {
	return filesets.Ref{Unit: w.unit(unit), Digest: "sha256:" + hash}
}

func preparedKey(t *testing.T, ref filesets.Ref) secret.PreparedItemKey {
	t.Helper()

	item, err := ref.Item().KeyRef()
	if err != nil {
		t.Fatalf("item of file set: %v", err)
	}

	return secrettest.PreparedKeyWrapped(t, item, "builtin-a")
}

func (w *world) reserve(t *testing.T) filesets.Reserve {
	t.Helper()

	ref := w.ref(unitOne, hashA)

	return filesets.Reserve{
		CreatedAt: now(), Key: preparedKey(t, ref), Ref: ref, CreatedBy: uploader,
		TarSize: 3, Manifest: []byte("sealed manifest"),
	}
}

func storedAs(attempt string) filesets.Stored {
	return filesets.Stored{Attempt: attempt, Digest: blob.Digest{Size: 9, MD5: [16]byte{4, 5}}}
}

func (w *world) mustReserve(t *testing.T) filesets.Record {
	t.Helper()

	rec, err := w.Reserve(t.Context(), w.reserve(t), w.acme.Fence())
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}

	return rec
}

func (w *world) mustCommit(t *testing.T, attempt string) filesets.Record {
	t.Helper()

	rec, err := w.Commit(t.Context(), w.ref(unitOne, hashA), storedAs(attempt), w.acme.Fence())
	if err != nil {
		t.Fatalf("commit: %v", err)
	}

	return rec
}

func storeRoundTrip(t *testing.T, w *world) {
	t.Helper()

	r := w.reserve(t)
	rec := w.mustReserve(t)

	want := filesets.Record{
		CreatedAt: r.CreatedAt, RedactedAt: time.Time{}, Ref: r.Ref, CreatedBy: r.CreatedBy, ItemKey: rec.ItemKey,
		TarSize: r.TarSize, Stored: filesets.Stored{Attempt: "", Digest: blob.Digest{Size: 0, MD5: [16]byte{}}},
		Manifest: r.Manifest,
	}
	if !reflect.DeepEqual(rec, want) {
		t.Errorf("reserved record = %+v, want %+v", rec, want)
	}

	_, err := w.Get(t.Context(), r.Ref)
	wantErr(t, "read of a file set with no tar file", err, filesets.ErrNotFound)

	keyRef, err := r.Ref.Item().KeyRef()
	if err != nil {
		t.Fatalf("key ref: %v", err)
	}

	if key, keyErr := w.b.GetItemKey(t.Context(), keyRef); keyErr != nil || key.ID != rec.ItemKey {
		t.Errorf("item key = %+v, %v, want the key %s of the record", key, keyErr, rec.ItemKey)
	}

	want.Stored = storedAs(filesets.NewAttempt())

	if rec = w.mustCommit(t, want.Stored.Attempt); !reflect.DeepEqual(rec, want) {
		t.Errorf("committed record = %+v, want %+v", rec, want)
	}

	if rec, err = w.Get(t.Context(), r.Ref); err != nil || !reflect.DeepEqual(rec, want) {
		t.Errorf("read record = %+v, %v, want %+v", rec, err, want)
	}
}

func storeHostileReserve(t *testing.T, w *world) {
	t.Helper()

	for name, change := range map[string]func(*filesets.Reserve){
		"no digest":           func(r *filesets.Reserve) { r.Ref.Digest = "" },
		"digest, no prefix":   func(r *filesets.Reserve) { r.Ref.Digest = hashA },
		"digest, upper case":  func(r *filesets.Reserve) { r.Ref.Digest = "sha256:" + strings.ToUpper(hashA) },
		"digest, short":       func(r *filesets.Reserve) { r.Ref.Digest = "sha256:" + hashA[1:] },
		"digest, path":        func(r *filesets.Reserve) { r.Ref.Digest = "sha256:../" + hashA[3:] },
		"unit, path":          func(r *filesets.Reserve) { r.Ref.Unit.ID = "../ws-two" },
		"unit, empty":         func(r *filesets.Reserve) { r.Ref.Unit.ID = "" },
		"tool, path":          func(r *filesets.Reserve) { r.Ref.Unit.Tool = "a/b" },
		"no creator":          func(r *filesets.Reserve) { r.CreatedBy = "" },
		"creator with NUL":    func(r *filesets.Reserve) { r.CreatedBy = "a\x00b" },
		"creator, not UTF-8":  func(r *filesets.Reserve) { r.CreatedBy = "a\xff" },
		"creator, too long":   func(r *filesets.Reserve) { r.CreatedBy = strings.Repeat("a", 1025) },
		"no time":             func(r *filesets.Reserve) { r.CreatedAt = time.Time{} },
		"time with a part":    func(r *filesets.Reserve) { r.CreatedAt = now().Add(time.Microsecond) },
		"tar, size 0":         func(r *filesets.Reserve) { r.TarSize = 0 },
		"tar, negative size":  func(r *filesets.Reserve) { r.TarSize = -1 },
		"no manifest":         func(r *filesets.Reserve) { r.Manifest = nil },
		"manifest, too large": func(r *filesets.Reserve) { r.Manifest = make([]byte, filesets.MaxSealedManifest+1) },
		"no prepared key":     func(r *filesets.Reserve) { r.Key = secret.PreparedItemKey{} },
	} {
		r := w.reserve(t)
		change(&r)

		_, err := w.Reserve(t.Context(), r, w.acme.Fence())
		wantErr(t, name, err, filesets.ErrInvalid)
	}
}

func storeHostileCommit(t *testing.T, w *world) {
	t.Helper()
	w.mustReserve(t)

	for name, attempt := range map[string]string{
		"empty": "", "path": "tar-../../x", "slash": "tar-a/b", "no prefix": "abc", "upper case": "tar-ABC",
		"prefix only": "tar-", "line break": "tar-a\n", "too long": "tar-" + strings.Repeat("a", 65),
	} {
		_, err := w.Commit(t.Context(), w.ref(unitOne, hashA), storedAs(attempt), w.acme.Fence())
		wantErr(t, name, err, filesets.ErrInvalid)
	}

	for name, digest := range map[string]blob.Digest{
		"no size": {Size: 0, MD5: [16]byte{1}}, "negative size": {Size: -1, MD5: [16]byte{1}},
	} {
		_, err := w.Commit(t.Context(), w.ref(unitOne, hashA),
			filesets.Stored{Attempt: "tar-a", Digest: digest}, w.acme.Fence())
		wantErr(t, name, err, filesets.ErrInvalid)
	}

	_, err := w.Commit(t.Context(), w.ref(unitOne, "x"), storedAs("tar-a"), w.acme.Fence())
	wantErr(t, "digest", err, filesets.ErrInvalid)

	_, err = w.Get(t.Context(), w.ref(unitOne, hashA))
	wantErr(t, "read after the refused commits", err, filesets.ErrNotFound)
}

func storeSecondReserve(t *testing.T, w *world) {
	t.Helper()

	first := w.mustReserve(t)

	r := w.reserve(t)
	r.Manifest, r.CreatedBy = []byte("another"), "bob"

	again, err := w.Reserve(t.Context(), r, w.acme.Fence())
	if err != nil || !reflect.DeepEqual(again, first) {
		t.Errorf("second reserve = %+v, %v, want the first record %+v", again, err, first)
	}
}

func storeSecondCommit(t *testing.T, w *world) {
	t.Helper()
	w.mustReserve(t)

	first := w.mustCommit(t, "tar-first")

	if again := w.mustCommit(t, "tar-second"); !reflect.DeepEqual(again, first) {
		t.Errorf("second commit = %+v, want the first record %+v", again, first)
	}
}

func storeParallelCommits(t *testing.T, w *world) {
	t.Helper()
	w.mustReserve(t)

	var (
		wg   sync.WaitGroup
		recs [writers]filesets.Record
		errs [writers]error
	)

	for i := range writers {
		wg.Go(func() {
			recs[i], errs[i] = w.Commit(
				t.Context(), w.ref(unitOne, hashA), storedAs(filesets.NewAttempt()), w.acme.Fence(),
			)
		})
	}

	wg.Wait()

	for i := range writers {
		if errs[i] != nil || recs[i].Stored != recs[0].Stored {
			t.Errorf("commit %d = %+v, %v, want the tar file %+v", i, recs[i].Stored, errs[i], recs[0].Stored)
		}
	}
}

func storeFailedKey(t *testing.T, w *world) {
	t.Helper()

	r := w.reserve(t)
	keyRef, err := r.Ref.Item().KeyRef()
	if err != nil {
		t.Fatalf("key ref: %v", err)
	}

	r.Key = secrettest.PreparedKeyFor(t, keyRef, -time.Second)
	_, err = w.Reserve(t.Context(), r, w.acme.Fence())
	wantErr(t, "reserve with an expired key", err, secret.ErrItemKeyAttemptExpired)

	r.Key = preparedKey(t, w.ref(unitOne, hashB))
	_, err = w.Reserve(t.Context(), r, w.acme.Fence())
	wantErr(t, "reserve with another item's key", err, filesets.ErrInvalid)

	_, err = w.b.GetItemKey(t.Context(), keyRef)
	wantErr(t, "item key after the failure", err, secret.ErrKeyNotFound)

	_, err = w.Commit(t.Context(), r.Ref, storedAs("tar-a"), w.acme.Fence())
	wantErr(t, "record after the failure", err, filesets.ErrNotFound)
}

func storeNoUnit(t *testing.T, w *world) {
	t.Helper()

	for name, change := range map[string]func(*history.Unit){
		"missing":            func(u *history.Unit) { u.ID = "ws-none" },
		"another namespace":  func(u *history.Unit) { u.ID = "ws-other" },
		"another tool":       func(u *history.Unit) { u.Tool = "pulumi" },
		"tool that is not a": func(u *history.Unit) { u.Tool = "nothing" },
	} {
		r := w.reserve(t)
		change(&r.Ref.Unit)

		_, err := w.Reserve(t.Context(), r, w.acme.Fence())
		wantErr(t, name, err, filesets.ErrUnitNotFound)
		wantErr(t, name+", check", w.CheckUnit(t.Context(), r.Ref.Unit), filesets.ErrUnitNotFound)
	}
}

func storeStaleFence(t *testing.T, w *world) {
	t.Helper()

	stale := w.acme.Fence()
	stale.FailoverVersion++

	_, err := w.Reserve(t.Context(), w.reserve(t), stale)
	wantErr(t, "reserve", err, namespace.ErrFenced)

	rec := w.mustReserve(t)

	_, err = w.Commit(t.Context(), rec.Ref, storedAs("tar-a"), stale)
	wantErr(t, "commit", err, namespace.ErrFenced)

	_, err = w.Get(t.Context(), rec.Ref)
	wantErr(t, "read after the refused commit", err, filesets.ErrNotFound)
}

func storeOtherFence(t *testing.T, w *world) {
	t.Helper()

	_, err := w.Reserve(t.Context(), w.reserve(t), w.other.Fence())
	wantErr(t, "reserve", err, namespace.ErrFenced)

	rec := w.mustReserve(t)

	_, err = w.Commit(t.Context(), rec.Ref, storedAs("tar-a"), w.other.Fence())
	wantErr(t, "commit", err, namespace.ErrFenced)

	_, err = w.RedactItem(t.Context(), w.redaction(t, rec), nil, redactEntry(rec), w.other.Fence())
	wantErr(t, "redact", err, namespace.ErrFenced)
}

func storeOtherUnit(t *testing.T, w *world) {
	t.Helper()
	w.mustReserve(t)
	w.mustCommit(t, "tar-a")

	other := w.ref(unitOne, hashA)
	other.Unit.Namespace = w.other.Name

	pulumi := w.ref(unitOne, hashA)
	pulumi.Unit.Tool = "pulumi"

	for name, ref := range map[string]filesets.Ref{
		"unit": w.ref(unitTwo, hashA), "digest": w.ref(unitOne, hashB), "namespace": other, "tool": pulumi,
		"digest that is not valid": w.ref(unitOne, "x"),
	} {
		_, err := w.Get(t.Context(), ref)
		wantErr(t, name, err, filesets.ErrNotFound)
	}
}

func storeCommitMissing(t *testing.T, w *world) {
	t.Helper()

	_, err := w.Commit(t.Context(), w.ref(unitOne, hashA), storedAs("tar-a"), w.acme.Fence())
	wantErr(t, "commit", err, filesets.ErrNotFound)
}

func storeHostileRedact(t *testing.T, w *world) {
	t.Helper()
	w.mustReserve(t)

	rec := w.mustCommit(t, "tar-a")

	for name, test := range map[string]struct {
		change func(*history.Redaction)
		want   error
	}{
		"plan":            {func(r *history.Redaction) { r.Item.Kind = secret.ItemKindPlan }, history.ErrInvalidRedaction},
		"state":           {func(r *history.Redaction) { r.Item.Kind = secret.ItemKindState }, history.ErrInvalidRedaction},
		"another key":     {func(r *history.Redaction) { r.ItemKey = secret.NewItemKeyID() }, history.ErrInvalidRedaction},
		"missing":         {func(r *history.Redaction) { r.Item.Item = hashB }, history.ErrItemNotFound},
		"another unit":    {func(r *history.Redaction) { r.Item.Unit.ID = unitTwo }, history.ErrItemNotFound},
		"another tool":    {func(r *history.Redaction) { r.Item.Unit.Tool = "pulumi" }, history.ErrItemNotFound},
		"no reason":       {func(r *history.Redaction) { r.Reason = "" }, history.ErrInvalidReason},
		"no redaction ID": {func(r *history.Redaction) { r.ID = "" }, history.ErrInvalidRedaction},
		"no blob":         {func(r *history.Redaction) { r.Blobs = nil }, history.ErrInProgress},
		"two blobs": {func(r *history.Redaction) {
			r.Blobs = append(r.Blobs, r.Blobs[0])
		}, filesets.ErrInvalid},
		"blob of another write": {func(r *history.Redaction) { r.Blobs[0] += "b" }, filesets.ErrInvalid},
		"blob below another directory": {func(r *history.Redaction) {
			r.Blobs[0] = "namespaces/ns-x/x/" + r.Blobs[0][strings.Index(r.Blobs[0].String(), "file-sets/"):]
		}, filesets.ErrInvalid},
	} {
		r := w.redaction(t, rec)
		test.change(&r)

		_, err := w.RedactItem(t.Context(), r, nil, redactEntry(rec), w.acme.Fence())
		wantErr(t, name, err, test.want)
		wantPrivate(t, err, r.Item.Item)
	}

	if got, err := w.Get(t.Context(), rec.Ref); err != nil || !got.RedactedAt.IsZero() {
		t.Errorf("record after the refused redactions = %+v, %v, want it not redacted", got, err)
	}
}

func storeRedacted(t *testing.T, w *world) {
	t.Helper()
	w.mustReserve(t)

	rec := w.mustCommit(t, "tar-a")

	if _, err := w.RedactItem(t.Context(), w.redaction(t, rec), nil, redactEntry(rec), w.acme.Fence()); err != nil {
		t.Fatalf("redact: %v", err)
	}

	got, err := w.Get(t.Context(), rec.Ref)
	if err != nil || !got.RedactedAt.Equal(redactedAt()) {
		t.Errorf("read after the redaction = %+v, %v, want the time %s", got, err, redactedAt())
	}

	_, err = w.RedactItem(t.Context(), w.redaction(t, rec), nil, redactEntry(rec), w.acme.Fence())
	wantErr(t, "repeat redaction", err, history.ErrRedacted)
	wantPrivate(t, err, rec.Ref.Item().Item)

	_, err = w.Commit(t.Context(), rec.Ref, storedAs("tar-b"), w.acme.Fence())
	wantErr(t, "commit", err, history.ErrRedacted)
	wantPrivate(t, err, rec.Ref.Item().Item)

	got, err = w.Reserve(t.Context(), w.reserve(t), w.acme.Fence())
	wantErr(t, "reserve", err, history.ErrRedacted)
	wantPrivate(t, err, rec.Ref.Item().Item)

	if got.Ref != rec.Ref || got.RedactedAt.IsZero() {
		t.Errorf("reserve of a redacted file set answers %+v, want its record", got)
	}
}

// CheckReserveRollback checks that a refused file set insert rolls back its
// key too. The fixture suppresses inserts into file_sets.
func CheckReserveRollback(t *testing.T, f Fixture, want error) {
	t.Helper()

	w := newWorld(t, f)
	r := w.reserve(t)
	_, err := w.Reserve(t.Context(), r, w.acme.Fence())
	wantErr(t, "reserve without an insert", err, want)

	_, err = w.b.GetItemKey(t.Context(), r.Key.Ref())
	wantErr(t, "key after a refused insert", err, secret.ErrKeyNotFound)
}
