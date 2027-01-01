package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
)

const (
	partsNS    = "ns-aaaaaaaaaaaaaaaaaaaa"
	partsOther = "ns-bbbbbbbbbbbbbbbbbbbb"
	partsMD5   = "00000000000000000000000000000001"
)

// smallLimits returns limits that a few entries reach.
func smallLimits() backupLimits {
	return backupLimits{partEntries: 2, partBytes: 4096, listEntries: 5}
}

func hexSum(data []byte) string {
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

// partsRig holds the target of a backup whose lists a test changes.
type partsRig struct {
	store  *partsStore
	prefix attemptPrefix
}

// partsStore counts the reads and the bytes that a caller read.
type partsStore struct {
	*mapStore

	endless blob.Key
	reads   int
	bytes   int64
}

func (s *partsStore) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	s.reads++

	if key == s.endless {
		return io.NopCloser(&countReader{store: s, inner: zeroReader{}}), nil
	}

	reader, err := s.mapStore.Get(ctx, key)
	if err != nil {
		return nil, err
	}

	return io.NopCloser(&countReader{store: s, inner: reader}), nil
}

type countReader struct {
	store *partsStore
	inner io.Reader
}

func (r *countReader) Read(p []byte) (int, error) {
	n, err := r.inner.Read(p)
	r.store.bytes += int64(n)

	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}

	if err != nil {
		return n, fmt.Errorf("read counted part: %w", err)
	}

	return n, nil
}

// zeroReader gives bytes with no end.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)

	return len(p), nil
}

func newPartsRig(t *testing.T) *partsRig {
	t.Helper()

	prefix, err := newAttemptPrefix("bkp-aaaaaaaaaaaaaaaaaaaa", "7")
	if err != nil {
		t.Fatalf("attempt prefix: %v", err)
	}

	return &partsRig{
		store:  &partsStore{mapStore: newMapStore(false, nil), endless: "", reads: 0, bytes: 0},
		prefix: prefix,
	}
}

func (r *partsRig) put(t *testing.T, list listName, number int, data []byte) {
	t.Helper()

	key, err := partKey(r.prefix, list, number)
	if err != nil {
		t.Fatalf("part key: %v", err)
	}

	if err := r.store.Put(t.Context(), key, bytes.NewReader(data)); err != nil {
		t.Fatalf("put part: %v", err)
	}
}

// raw stores the parts data of list, and returns a manifest entry that fits
// them: an attacker who writes to the target makes the hash fit.
func (r *partsRig) raw(t *testing.T, list listName, sum int64, data ...string) listParts {
	t.Helper()

	out := listParts{Parts: []partRef{}, Count: 0, Bytes: sum}

	for i, text := range data {
		r.put(t, list, i+1, []byte(text))

		entries := strings.Count(text, "\n")
		out.Parts = append(out.Parts, partRef{SHA256: hexSum([]byte(text)), Size: int64(len(text)), Entries: entries})
		out.Count += int64(entries)
	}

	return out
}

// lines returns the lines of entries, with no check of them.
func lines[E partEntry](t *testing.T, entries ...E) string {
	t.Helper()

	var out strings.Builder

	for _, entry := range entries {
		line, err := encodeLine(entry)
		if err != nil {
			t.Fatalf("encode line: %v", err)
		}

		out.Write(line)
	}

	return out.String()
}

// store writes entries with encodePart in parts of the small limit.
func storeList[E partEntry](t *testing.T, r *partsRig, list listName, entries ...E) listParts {
	t.Helper()

	var (
		out  = listParts{Parts: []partRef{}, Count: int64(len(entries)), Bytes: 0}
		prev string
	)

	for page := range slices.Chunk(entries, smallLimits().partEntries) {
		object, ref, err := encodePart(list, smallLimits(), prev, page)
		if err != nil {
			t.Fatalf("encode part of %s: %v", list, err)
		}

		out.Parts = append(out.Parts, ref)
		r.put(t, list, len(out.Parts), object.data)

		for _, entry := range page {
			out.Bytes += entry.entryBytes()
		}

		if prev, err = page[len(page)-1].orderKey(); err != nil {
			t.Fatalf("key of an entry: %v", err)
		}
	}

	return out
}

func fileKey(ns, sha string) string { return "namespaces/" + ns + "/registry/sha256/" + sha }

func goodBlob(key string, size int64) blobLine {
	return blobLine{Key: key, MD5: partsMD5, SHA256: hexSum([]byte(key)), Size: size, Sealed: false}
}

func goodDamaged(key string, size int64) DamagedBlob {
	return DamagedBlob{
		Key: key, State: DamageMissing, Reason: ReasonAbsent, MD5: partsMD5, Size: size, Sealed: false,
	}
}

func goodFile(ns, sha string, size int64) registryLine {
	return registryLine{Namespace: ns, SHA256: sha, Release: "net", Version: "1.0.0", Size: size}
}

// goodEntries is the entries of a backup that checkLists accepts.
type goodEntries struct {
	unverified []string
	blobs      []blobLine
	damaged    []DamagedBlob
	files      []registryLine
}

func newGoodEntries() goodEntries {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	file := goodBlob(fileKey(partsNS, first), 5)
	file.SHA256 = first

	return goodEntries{
		unverified: []string{"namespaces/" + partsNS + "/plan/p9"},
		blobs: []blobLine{
			goodBlob("namespaces/"+partsNS+"/job/j1", 1), goodBlob("namespaces/"+partsNS+"/job/j3", 2),
			file, goodBlob("namespaces/"+partsNS+"/state/s1", 3), goodBlob("namespaces/"+partsOther+"/state/s1", 4),
		},
		damaged: []DamagedBlob{
			goodDamaged("namespaces/"+partsNS+"/job/j2", 7), goodDamaged(fileKey(partsNS, second), 6),
			goodDamaged("namespaces/"+partsOther+"/state/s2", 8),
		},
		files: []registryLine{goodFile(partsNS, first, 5), goodFile(partsNS, second, 6)},
	}
}

func (r *partsRig) lists(t *testing.T, e goodEntries) backupLists {
	t.Helper()

	return backupLists{
		unverified: e.unverified, blobs: storeList(t, r, listBlobs, e.blobs...),
		damaged:       storeList(t, r, listDamaged, e.damaged...),
		registryFiles: storeList(t, r, listRegistryFiles, e.files...),
	}
}

func (r *partsRig) check(ctx context.Context, lists backupLists) error {
	_, err := checkLists(ctx, r.store, r.prefix, lists, smallLimits())

	return err
}

// readAll returns each entry of a list.
func readAll[E partEntry](t *testing.T, reader *listReader[E], err error) []E {
	t.Helper()

	if err != nil || reader == nil {
		t.Fatalf("make the reader: %v", err)
	}

	var out []E

	for {
		entry, more, err := reader.next(t.Context())
		if err != nil {
			t.Fatalf("read the list: %v", err)
		}

		if !more {
			return out
		}

		out = append(out, entry)
	}
}

// TestCheckListsAcceptsTheLists proves that the lists of the writer pass, that
// each part is read one time, and that the readers give the same entries.
func TestCheckListsAcceptsTheLists(t *testing.T) {
	t.Parallel()

	r, want := newPartsRig(t), newGoodEntries()
	lists := r.lists(t, want)

	checked, err := checkLists(t.Context(), r.store, r.prefix, lists, smallLimits())
	if err != nil {
		t.Fatalf("checkLists = %v, want nil", err)
	}

	if parts := len(
		lists.blobs.Parts,
	) + len(
		lists.damaged.Parts,
	) + len(
		lists.registryFiles.Parts,
	); r.store.reads != parts {
		t.Fatalf("checkLists reads %d objects, want each of the %d parts one time", r.store.reads, parts)
	}

	blobs, blobErr := checked.blobs()
	if got := readAll(t, blobs, blobErr); !slices.Equal(got, want.blobs) {
		t.Errorf("blobs = %+v, want %+v", got, want.blobs)
	}

	damaged, damagedErr := checked.damaged()
	if got := readAll(t, damaged, damagedErr); !slices.Equal(got, want.damaged) {
		t.Errorf("damaged = %+v, want %+v", got, want.damaged)
	}

	files, filesErr := checked.registryFiles()
	if got := readAll(t, files, filesErr); !slices.Equal(got, want.files) {
		t.Errorf("registry files = %+v, want %+v", got, want.files)
	}

	empty := listParts{Parts: []partRef{}, Count: 0, Bytes: 0}
	noBlobs := backupLists{
		unverified: nil, blobs: empty, damaged: empty, registryFiles: empty,
	}
	if err := r.check(t.Context(), noBlobs); err != nil {
		t.Errorf("checkLists of a backup with no blob = %v, want nil", err)
	}
}

// TestListNumbersRefuseBeforeARead proves that the numbers of a list that no
// writer makes are refused before any part is read, for each of the lists.
//
// Removal test: remove a case of listParts.check.
func TestListNumbersRefuseBeforeARead(t *testing.T) {
	t.Parallel()

	sha := strings.Repeat("a", 64)
	part := func(entries int) partRef { return partRef{SHA256: sha, Size: 10, Entries: entries} }

	cases := map[string]listParts{
		"no parts member":        {Parts: nil, Count: 0, Bytes: 0},
		"a size of 0":            {Parts: []partRef{{SHA256: sha, Size: 0, Entries: 1}}, Count: 1, Bytes: 1},
		"a size of -1":           {Parts: []partRef{{SHA256: sha, Size: -1, Entries: 1}}, Count: 1, Bytes: 1},
		"a size above the limit": {Parts: []partRef{{SHA256: sha, Size: 4097, Entries: 1}}, Count: 1, Bytes: 1},
		"0 entries":              {Parts: []partRef{part(0)}, Count: 0, Bytes: 0},
		"-1 entries":             {Parts: []partRef{part(2), part(-1)}, Count: 1, Bytes: 1},
		"too many entries":       {Parts: []partRef{part(3)}, Count: 3, Bytes: 1},
		"a short part first":     {Parts: []partRef{part(1), part(2)}, Count: 3, Bytes: 1},
		"too many parts":         {Parts: []partRef{part(2), part(2), part(2), part(1)}, Count: 7, Bytes: 1},
		"a list above the limit": {Parts: []partRef{part(2), part(2), part(2)}, Count: 6, Bytes: 1},
		"another count":          {Parts: []partRef{part(2)}, Count: 1, Bytes: 1},
		"a count of -1":          {Parts: []partRef{}, Count: -1, Bytes: 0},
		"a sum of -1":            {Parts: []partRef{part(1)}, Count: 1, Bytes: -1},
		"a sum of no part":       {Parts: []partRef{}, Count: 0, Bytes: 1},
		"a short SHA-256":        {Parts: []partRef{{SHA256: sha[1:], Size: 10, Entries: 1}}, Count: 1, Bytes: 1},
		"an upper case SHA-256": {
			Parts: []partRef{{SHA256: strings.ToUpper(sha), Size: 10, Entries: 1}}, Count: 1, Bytes: 1,
		},
		"a SHA-256 that is a path": {
			Parts: []partRef{{SHA256: "../" + sha[3:], Size: 10, Entries: 1}}, Count: 1, Bytes: 1,
		},
	}

	for name, bad := range cases {
		for _, list := range []listName{listBlobs, listDamaged, listRegistryFiles} {
			t.Run(name+" in "+string(list), func(t *testing.T) {
				t.Parallel()

				r := newPartsRig(t)

				if err := bad.check(list, smallLimits()); !errors.Is(err, ErrCorrupt) {
					t.Errorf("check = %v, want ErrCorrupt", err)
				}

				if err := newReaderOf(r, list, bad); !errors.Is(err, ErrCorrupt) {
					t.Errorf("a reader of the list = %v, want ErrCorrupt", err)
				}

				if r.store.reads != 0 {
					t.Errorf("the refusal reads %d objects, want 0", r.store.reads)
				}
			})
		}
	}
}

// newReaderOf returns the error of a new reader of list.
func newReaderOf(r *partsRig, list listName, parts listParts) error {
	var err error

	switch list {
	case listBlobs:
		_, err = newListReader[blobLine](r.store, r.prefix, list, parts, smallLimits())
	case listDamaged:
		_, err = newListReader[DamagedBlob](r.store, r.prefix, list, parts, smallLimits())
	case listRegistryFiles:
		_, err = newListReader[registryLine](r.store, r.prefix, list, parts, smallLimits())
	default:
		return corruptList(list, "unknown list")
	}

	return err
}

func testBlobPartKey(t *testing.T, r *partsRig, number int) blob.Key {
	t.Helper()

	k, err := partKey(r.prefix, listBlobs, number)
	if err != nil {
		t.Fatalf("part key: %v", err)
	}

	return k
}

func readBlobPart(t *testing.T, r *partsRig, number int) []byte {
	t.Helper()

	reader, err := r.store.mapStore.Get(t.Context(), testBlobPartKey(t, r, number))
	if err != nil {
		t.Fatalf("get part: %v", err)
	}

	data, readErr := io.ReadAll(reader)
	if closeErr := errors.Join(readErr, reader.Close()); closeErr != nil {
		t.Fatalf("read part: %v", closeErr)
	}

	return data
}

// TestPartObjectsAreCompared proves that a part whose object does not match
// the manifest is refused, and that a read stops one byte after the size.
//
// Removal test: remove the check of the size or of the SHA-256 in decodePart,
// or the limit of the read.
func TestPartObjectsAreCompared(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(t *testing.T, r *partsRig){
		"a missing part": func(t *testing.T, r *partsRig) {
			t.Helper()

			if err := r.store.Delete(t.Context(), testBlobPartKey(t, r, 2)); err != nil {
				t.Fatalf("delete part: %v", err)
			}
		},
		"a cut part": func(t *testing.T, r *partsRig) {
			t.Helper()

			data := readBlobPart(t, r, 2)
			r.put(t, listBlobs, 2, data[:len(data)-1])
		},
		"one more byte": func(t *testing.T, r *partsRig) {
			t.Helper()
			r.put(t, listBlobs, 2, append(readBlobPart(t, r, 2), '\n'))
		},
		"a changed byte": func(t *testing.T, r *partsRig) {
			t.Helper()
			r.put(t, listBlobs, 2, bytes.Replace(readBlobPart(t, r, 2), []byte(`"size":3`), []byte(`"size":4`), 1))
		},
		"two parts in each other's place": func(t *testing.T, r *partsRig) {
			t.Helper()

			first, second := readBlobPart(t, r, 1), readBlobPart(t, r, 2)
			r.put(t, listBlobs, 1, second)
			r.put(t, listBlobs, 2, first)
		},
		"bytes with no end": func(t *testing.T, r *partsRig) {
			t.Helper()
			r.store.endless = testBlobPartKey(t, r, 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newPartsRig(t)
			lists := r.lists(t, newGoodEntries())
			change(t, r)

			if err := r.check(t.Context(), lists); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("checkLists = %v, want ErrCorrupt", err)
			}

			limit := int64(0)
			for _, part := range slices.Concat(lists.blobs.Parts, lists.damaged.Parts, lists.registryFiles.Parts) {
				limit += part.Size + 1
			}

			if r.store.bytes > limit {
				t.Fatalf("the refusal reads %d bytes, want at most %d", r.store.bytes, limit)
			}
		})
	}
}

// TestDecodePartComparesTheObject gives bytes that are valid lines straight to
// decodePart, with a manifest entry that does not fit them.
func TestDecodePartComparesTheObject(t *testing.T) {
	t.Parallel()

	data := []byte(lines(t, goodBlob("namespaces/"+partsNS+"/job/j1", 1)))
	good := partRef{SHA256: hexSum(data), Size: int64(len(data)), Entries: 1}

	if _, err := decodePart[blobLine](listBlobs, good, "", data); err != nil {
		t.Fatalf("decodePart = %v, want nil", err)
	}

	size, sum, entries := good, good, good
	size.Size++
	sum.SHA256 = strings.Repeat("0", 64)
	entries.Entries = 2

	for name, ref := range map[string]partRef{
		"another size": size, "another SHA-256": sum, "another number of entries": entries,
	} {
		if _, err := decodePart[blobLine](listBlobs, ref, "", data); !errors.Is(err, ErrCorrupt) {
			t.Errorf("decodePart with %s = %v, want ErrCorrupt", name, err)
		}
	}
}

// TestPartEntriesAreChecked proves that a part whose hash fits its bytes is
// refused when an entry is not valid.
//
// Removal test: remove a check of decodePart, of decodeLine, of the check of an
// entry, or of the sum of the sizes.
func TestPartEntriesAreChecked(t *testing.T) {
	t.Parallel()

	const root = "namespaces/" + partsNS

	a, b, c := goodBlob(root+"/job/a", 1), goodBlob(root+"/job/b", 2), goodBlob(root+"/job/c", 3)
	line := func(change func(l *blobLine)) string {
		l := a
		change(&l)

		return lines(t, l)
	}
	d1, d2 := goodDamaged(root+"/job/a", 1), goodDamaged(root+"/job/b", 2)
	damagedLine := func(change func(l *DamagedBlob)) string {
		l := d1
		change(&l)

		return lines(t, l)
	}
	sha := strings.Repeat("a", 64)
	f1, f2 := goodFile(partsNS, sha, 1), goodFile(partsOther, sha, 2)
	good := lines(t, a)

	type entryCase struct {
		name  string
		list  listName
		parts []string
		sum   int64
	}

	cases := []entryCase{
		{"a key two times in a part", listBlobs, []string{lines(t, a, a)}, 2},
		{"a key two times in two parts", listBlobs, []string{lines(t, a, b), lines(t, b)}, 5},
		{"keys that are not in order in a part", listBlobs, []string{lines(t, b, a)}, 3},
		{"keys that are not in order in two parts", listBlobs, []string{lines(t, b, c), lines(t, a)}, 6},
		{
			"a key outside the namespaces",
			listBlobs,
			[]string{line(func(l *blobLine) { l.Key = "backups/x/live.json" })},
			1,
		},
		{"a key with dots", listBlobs, []string{line(func(l *blobLine) { l.Key = root + "/../x" })}, 1},
		{"no key", listBlobs, []string{line(func(l *blobLine) { l.Key = "" })}, 1},
		{"a negative size", listBlobs, []string{line(func(l *blobLine) { l.Size = -1 })}, -1},
		{"a short MD5", listBlobs, []string{line(func(l *blobLine) { l.MD5 = "00" })}, 1},
		{"an upper case MD5", listBlobs, []string{line(func(l *blobLine) { l.MD5 = strings.Repeat("A", 32) })}, 1},
		{"no SHA-256", listBlobs, []string{line(func(l *blobLine) { l.SHA256 = "" })}, 1},
		{
			"an upper case SHA-256",
			listBlobs,
			[]string{line(func(l *blobLine) { l.SHA256 = strings.Repeat("A", 64) })},
			1,
		},
		{"an unknown member", listBlobs, []string{strings.Replace(good, "}", `,"x":1}`, 1)}, 1},
		{"a member two times", listBlobs, []string{strings.Replace(good, "}", `,"size":1}`, 1)}, 1},
		{"a member in other case", listBlobs, []string{strings.Replace(good, `"size"`, `"SIZE"`, 1)}, 1},
		{"other white space", listBlobs, []string{strings.Replace(good, ",", ", ", 1)}, 1},
		{"a carriage return", listBlobs, []string{strings.Replace(good, "\n", "\r\n", 1)}, 1},
		{"an empty line", listBlobs, []string{good + "\n"}, 1},
		{"a line with two values", listBlobs, []string{strings.TrimSuffix(good, "\n") + lines(t, b)}, 1},
		{"a line that is null", listBlobs, []string{"null\n"}, 0},
		{"a line that is no JSON", listBlobs, []string{"x\n"}, 0},
		{"no line feed at the end", listBlobs, []string{good + strings.TrimSuffix(lines(t, b), "\n")}, 3},
		{"another sum", listBlobs, []string{good}, 2},
		{"a sum above the largest int64", listBlobs, []string{
			lines(t, goodBlob(root+"/job/a", math.MaxInt64), goodBlob(root+"/job/b", 2)),
		}, math.MaxInt64},
		{"a damaged key two times", listDamaged, []string{lines(t, d1, d1)}, 2},
		{"damaged keys in two parts not in order", listDamaged, []string{lines(t, d1, d2), lines(t, d1)}, 4},
		{"an unknown state", listDamaged, []string{damagedLine(func(l *DamagedBlob) { l.State = "x" })}, 1},
		{
			"a reason that does not fit",
			listDamaged,
			[]string{damagedLine(func(l *DamagedBlob) { l.Reason = ReasonSize })},
			1,
		},
		{"a damaged key outside the namespaces", listDamaged, []string{
			damagedLine(func(l *DamagedBlob) { l.Key = "restore-tmp/x" }),
		}, 1},
		{"another sum of the damaged blobs", listDamaged, []string{lines(t, d1)}, 3},
		{"a file two times", listRegistryFiles, []string{lines(t, f1, f1)}, 2},
		{"namespaces that are not in order", listRegistryFiles, []string{lines(t, f2, f1)}, 3},
		{"a namespace that is a path", listRegistryFiles, []string{lines(t, goodFile("../x", sha, 1))}, 1},
		{"a file with a hash that is a path", listRegistryFiles, []string{lines(t, goodFile(partsNS, "../x", 1))}, 1},
		{"a file with a negative size", listRegistryFiles, []string{lines(t, goodFile(partsNS, sha, -1))}, -1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newPartsRig(t)
			parts := r.raw(t, tc.list, tc.sum, tc.parts...)

			if err := drain(t.Context(), r, tc.list, parts); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("read the list = %v, want ErrCorrupt", err)
			}
		})
	}
}

// drain reads list to its end and returns the first error.
func drain(ctx context.Context, r *partsRig, list listName, parts listParts) error {
	switch list {
	case listBlobs:
		return drainOf[blobLine](ctx, r, list, parts)
	case listDamaged:
		return drainOf[DamagedBlob](ctx, r, list, parts)
	case listRegistryFiles:
		return drainOf[registryLine](ctx, r, list, parts)
	}

	return corruptList(list, "unknown list")
}

func drainOf[E partEntry](ctx context.Context, r *partsRig, list listName, parts listParts) error {
	reader, err := newListReader[E](r.store, r.prefix, list, parts, smallLimits())
	if err != nil {
		return err
	}

	for {
		if _, more, err := reader.next(ctx); err != nil || !more {
			return err
		}
	}
}

// TestCheckListsRefusesHostileLists proves the rules between the lists. Each
// list alone is valid.
//
// Removal test: remove a rule of listCheck or of namedReader.
func TestCheckListsRefusesHostileLists(t *testing.T) {
	t.Parallel()

	third := strings.Repeat("c", 64)

	for name, change := range map[string]func(e *goodEntries){
		"a key in the blobs and in the damaged blobs": func(e *goodEntries) { e.damaged[0].Key = e.blobs[0].Key },
		"a key in the blobs and in the unverified keys": func(e *goodEntries) {
			e.unverified = append(e.unverified, e.blobs[4].Key)
		},
		"a key in the damaged blobs and in the unverified keys": func(e *goodEntries) {
			e.unverified = append(e.unverified, e.damaged[2].Key)
		},
		"a file with no blob, before the last blob": func(e *goodEntries) { e.files[1].SHA256 = third },
		"a file with no blob, after the last blob": func(e *goodEntries) {
			e.files = append(e.files, goodFile("ns-cccccccccccccccccccc", third, 1))
		},
		"a file with another size than its blob":         func(e *goodEntries) { e.files[0].Size++ },
		"a file with another size than its damaged blob": func(e *goodEntries) { e.files[1].Size++ },
		"a file with another SHA-256 than its blob":      func(e *goodEntries) { e.blobs[2].SHA256 = third },
		"a file whose blob is sealed":                    func(e *goodEntries) { e.blobs[2].Sealed = true },
		"a damaged file with no release":                 func(e *goodEntries) { e.files = e.files[:1] },
		"a file above the limit": func(e *goodEntries) {
			e.files[0].Size, e.blobs[2].Size = MaxRegistryFileBytes+1, MaxRegistryFileBytes+1
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r, entries := newPartsRig(t), newGoodEntries()
			change(&entries)

			if err := r.check(t.Context(), r.lists(t, entries)); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("checkLists = %v, want ErrCorrupt", err)
			}
		})
	}
}

// TestCheckListsLimitsEachFile checks the streaming restore limit per file.
func TestCheckListsLimitsEachFile(t *testing.T) {
	t.Parallel()

	files := func(namespaces ...string) goodEntries {
		var out goodEntries

		for i, ns := range namespaces {
			sha := strings.Repeat(string(rune('a'+i)), 64)
			line := goodBlob(fileKey(ns, sha), MaxRegistryFileBytes)
			line.SHA256 = sha
			out.blobs = append(out.blobs, line)
			out.files = append(out.files, goodFile(ns, sha, MaxRegistryFileBytes))
		}

		return out
	}

	r := newPartsRig(t)
	if err := r.check(t.Context(), r.lists(t, files(partsNS, partsNS, partsNS, partsNS, partsOther))); err != nil {
		t.Errorf("checkLists at the limit = %v, want nil", err)
	}

	r = newPartsRig(t)
	entries := files(partsNS, partsNS, partsNS, partsNS, partsNS)
	if err := r.check(t.Context(), r.lists(t, entries)); err != nil {
		t.Errorf("five files at the per-file limit: %v", err)
	}

	r = newPartsRig(t)
	entries = files(partsNS)
	entries.files[0].Size++
	entries.blobs[0].Size++
	if err := r.check(t.Context(), r.lists(t, entries)); !errors.Is(err, ErrCorrupt) {
		t.Errorf("one oversized file = %v, want ErrCorrupt", err)
	}
}

// TestEncodePartRefusesWhatTheReaderRefuses proves that the writer never makes
// a part that the reader refuses.
//
// Removal test: remove the call of decodePart, the compare of the entries, or
// the limits in encodePart.
func TestEncodePartRefusesWhatTheReaderRefuses(t *testing.T) {
	t.Parallel()

	const root = "namespaces/" + partsNS

	a, b, c := goodBlob(root+"/job/a", 1), goodBlob(root+"/job/b", 2), goodBlob(root+"/job/c", 3)
	sealed := goodBlob("installation/x", 1)

	for name, entries := range map[string][]blobLine{
		"no entry": {}, "too many entries": {a, b, c}, "no order": {b, a}, "a protected key": {sealed},
	} {
		if _, _, err := encodePart(listBlobs, smallLimits(), "", entries); !errors.Is(err, ErrCorrupt) {
			t.Errorf("encodePart with %s = %v, want ErrCorrupt", name, err)
		}
	}

	if _, _, err := encodePart(listBlobs, smallLimits(), b.Key, []blobLine{a}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("encodePart with a key before the part = %v, want ErrCorrupt", err)
	}

	small := smallLimits()
	small.partBytes = 10

	if _, _, err := encodePart(listBlobs, small, "", []blobLine{a}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("encodePart above the size of a part = %v, want ErrCorrupt", err)
	}

	bad := goodFile(partsNS, strings.Repeat("a", 64), 1)
	bad.Release = "net\xff"

	if _, _, err := encodePart(listRegistryFiles, smallLimits(), "", []registryLine{bad}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("encodePart with bytes that are no text = %v, want ErrCorrupt", err)
	}
}

// TestLargestPartFitsItsLimit proves that a part of the longest keys is below
// the limit of the size.
func TestLargestPartFitsItsLimit(t *testing.T) {
	t.Parallel()

	limits := maxBackupLimits()
	root := "namespaces/" + partsNS + "/"
	entries := make([]blobLine, 0, limits.partEntries)

	for i := range limits.partEntries {
		name := fmt.Sprintf("%05d", i)
		line := goodBlob(root+name+strings.Repeat("a", 512-len(root)-len(name)), math.MaxInt64)
		line.Sealed = true
		entries = append(entries, line)
	}

	object, ref, err := encodePart(listBlobs, limits, "", entries)
	if err != nil {
		t.Fatalf("encodePart of the largest part = %v, want nil", err)
	}

	t.Logf("the largest part has %d bytes, the limit is %d", ref.Size, limits.partBytes)

	if int64(len(object.data)) != ref.Size {
		t.Fatalf("the part has %d bytes, its entry says %d", len(object.data), ref.Size)
	}
}

// TestListTooLong proves the limit of a list and the text of its error.
func TestListTooLong(t *testing.T) {
	t.Parallel()

	limits := maxBackupLimits()
	if err := limits.checkCount(listBlobs, 10_000_000); err != nil {
		t.Errorf("checkCount at the limit = %v, want nil", err)
	}

	err := limits.checkCount(listBlobs, 10_000_001)
	if err == nil || !errors.Is(err, ErrListTooLong) {
		t.Fatalf("checkCount above the limit = %v, want ErrListTooLong", err)
	}

	if text := err.Error(); !strings.Contains(text, "10000000") || !strings.Contains(text, `"blobs"`) ||
		!strings.Contains(text, "opendustpan backup") {
		t.Errorf("text = %q, want the limit, the list and the command", text)
	}
}

// FuzzDecodePart checks that the reader never panics on a part whose hash
// fits, and that each part that it accepts has the bytes of the writer.
func FuzzDecodePart(f *testing.F) {
	good, err := encodeLine(goodBlob("namespaces/"+partsNS+"/job/a", 1))
	if err != nil {
		f.Fatal(err)
	}

	f.Add(good)
	f.Add(append(bytes.Clone(good), good...))
	f.Add([]byte("null\n"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		ref := partRef{SHA256: hexSum(data), Size: int64(len(data)), Entries: bytes.Count(data, []byte{'\n'})}

		entries, err := decodePart[blobLine](listBlobs, ref, "", data)
		if err != nil || len(entries) == 0 {
			return
		}

		limits := backupLimits{partEntries: len(entries), partBytes: int64(len(data)), listEntries: int64(len(entries))}

		object, _, err := encodePart(listBlobs, limits, "", entries)
		if err != nil || !bytes.Equal(object.data, data) {
			t.Fatalf("encodePart of the entries = %v, want the same bytes", err)
		}
	})
}
