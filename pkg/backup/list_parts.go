package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"

	"opendustpan.org/opendustpan/pkg/blob"
)

// listParts is what the manifest holds for a list in parts: the number of
// entries, the sum of the sizes that the entries name, and each part.
type listParts struct {
	Parts []partRef `json:"parts"`
	Count int64     `json:"count"`
	Bytes int64     `json:"bytes"`
}

// partRef is what the manifest holds for one part. It names no key: the
// reader makes the key from the attempt, the list and the position, so a
// changed manifest cannot point to another object.
type partRef struct {
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Entries int    `json:"entries"`
}

// checkedObject is the bytes of a part that the reader accepts. Only
// encodePart makes one, so no code path stores a part that the reader
// refuses.
type checkedObject struct {
	data []byte
}

// partEntry is one line of a part.
type partEntry interface {
	comparable
	// orderKey returns the blob key of the entry. The keys of a list go up
	// from one entry to the next, also from one part to the next.
	orderKey() (string, error)
	// bytes returns the size that the entry names.
	bytes() int64
	// check refuses an entry that is not valid.
	check() error
}

// blobLine is a line of the list of the blobs. SHA256 is the SHA-256 of the
// stored bytes in the target, in lowercase hex, as Size and MD5 are.
type blobLine struct {
	Key    string `json:"key"`
	MD5    string `json:"md5"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Sealed bool   `json:"sealed,omitempty"`
}

func (b blobLine) orderKey() (string, error) { return b.Key, nil }

func (b blobLine) bytes() int64 { return b.Size }

func (b blobLine) check() error {
	if err := checkRestoreKey(b.Key); err != nil {
		return err
	}

	if !lowerHex(b.MD5, blob.NewMD5().Size()) || !lowerHex(b.SHA256, sha256.Size) || b.Size < 0 {
		return fmt.Errorf("an entry needs a size, a lowercase MD5 and a lowercase SHA-256: %w", ErrCorrupt)
	}

	return nil
}

func (d DamagedBlob) orderKey() (string, error) { return d.Key, nil }

func (d DamagedBlob) bytes() int64 { return d.Size }

func (d DamagedBlob) check() error { return validDamagedEntry(d) }

// registryLine is a line of the list of the registry files. The files are in
// the order of the namespace ID and the SHA-256, which is the order of their
// blob keys.
type registryLine struct {
	Namespace string `json:"namespace"`
	SHA256    string `json:"sha256"`
	Release   string `json:"release"`
	Version   string `json:"version"`
	Size      int64  `json:"size"`
}

func (r registryLine) orderKey() (string, error) { return RegistryFileBlobKey(r.Namespace, r.SHA256) }

func (r registryLine) bytes() int64 { return r.Size }

func (r registryLine) check() error {
	if _, err := RegistryFileBlobKey(r.Namespace, r.SHA256); err != nil {
		return err
	}

	if r.Size < 0 {
		return fmt.Errorf("an entry has a negative size: %w", ErrCorrupt)
	}

	return nil
}

// lowerHex reports whether text is size bytes in lowercase hex.
func lowerHex(text string, size int) bool {
	raw, err := hex.DecodeString(text)

	return err == nil && len(raw) == size && hex.EncodeToString(raw) == text
}

// corruptList returns an ErrCorrupt for a list in parts.
func corruptList(list listName, format string, args ...any) error {
	return fmt.Errorf("list %q of the backup: %s: %w", string(list), fmt.Sprintf(format, args...), ErrCorrupt)
}

// check refuses the numbers of a list that no writer makes. It runs before any
// part is read, so it bounds what one manifest can cost: each part has a size
// below the limit, and the number of parts has a limit.
func (p listParts) check(list listName, limits backupLimits) error {
	switch {
	case p.Parts == nil:
		return corruptList(list, "the parts are missing")
	case int64(len(p.Parts)) > limits.maxParts():
		return corruptList(list, "%d parts, the limit is %d", len(p.Parts), limits.maxParts())
	case p.Bytes < 0 || len(p.Parts) == 0 && p.Bytes != 0:
		return corruptList(list, "the sum of the sizes is %d", p.Bytes)
	}

	var count int64

	for i, part := range p.Parts {
		last := i == len(p.Parts)-1

		switch {
		case part.Entries < 1 || part.Entries > limits.partEntries || !last && part.Entries != limits.partEntries:
			return corruptList(list, "part %d has %d entries", i+1, part.Entries)
		case part.Size < 1 || part.Size > limits.partBytes:
			return corruptList(list, "part %d has a size of %d bytes, the limit is %d", i+1, part.Size, limits.partBytes)
		case !lowerHex(part.SHA256, sha256.Size):
			return corruptList(list, "part %d has no lowercase SHA-256", i+1)
		}

		count += int64(part.Entries)
	}

	if count != p.Count || count > limits.listEntries {
		return corruptList(list, "%d entries, its parts hold %d, the limit is %d", p.Count, count, limits.listEntries)
	}

	return nil
}

// encodePart returns the bytes of a part and its entry in the manifest. prev
// is the last key of the part before it. It gives the bytes to decodePart, the
// function of the reader, and returns them only when decodePart gives the same
// entries.
func encodePart[E partEntry](list listName, limits backupLimits, prev string, entries []E) (
	checkedObject, partRef, error,
) {
	var (
		none checkedObject
		buf  bytes.Buffer
	)

	for _, entry := range entries {
		line, err := encodeLine(entry)
		if err != nil {
			return none, partRef{}, fmt.Errorf("list %q of the backup: %w", string(list), err)
		}

		buf.Write(line)
	}

	sum := sha256.Sum256(buf.Bytes())
	ref := partRef{SHA256: hex.EncodeToString(sum[:]), Size: int64(buf.Len()), Entries: len(entries)}

	if len(entries) < 1 || len(entries) > limits.partEntries || ref.Size > limits.partBytes {
		return none, partRef{}, corruptList(list, "a part of %d entries and %d bytes is not valid", len(entries), ref.Size)
	}

	read, err := decodePart[E](list, ref, prev, buf.Bytes())
	if err != nil {
		return none, partRef{}, err
	}

	for i := range entries {
		if read[i] != entries[i] {
			return none, partRef{}, corruptList(list, "entry %d changes when it is written", i)
		}
	}

	return checkedObject{data: buf.Bytes()}, ref, nil
}

// encodeLine returns the only form of the line of entry.
func encodeLine[E partEntry](entry E) ([]byte, error) {
	line, err := json.Marshal(entry)
	if err != nil {
		return nil, fmt.Errorf("encode an entry: %w", err)
	}

	return append(line, '\n'), nil
}

// decodePart returns the entries of the part data that ref names. prev is the
// last key of the part before it. It refuses data with another size or
// SHA-256, another number of entries, an entry that is not valid, a key that is
// not after the key before it, and a line that is not in the form of the
// writer: an unknown member, a member two times, other white space, an empty
// line or a line with two values.
func decodePart[E partEntry](list listName, ref partRef, prev string, data []byte) ([]E, error) {
	if int64(len(data)) != ref.Size {
		return nil, corruptList(list, "a part has another size than the %d bytes of the manifest", ref.Size)
	}

	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != ref.SHA256 {
		return nil, corruptList(list, "a part does not match the SHA-256 of the manifest")
	}

	// The count comes before the decode, so the memory for the entries has the
	// limit of the manifest check.
	if lines := bytes.Count(data, []byte{'\n'}); lines != ref.Entries {
		return nil, corruptList(list, "a part has %d lines, the manifest names %d entries", lines, ref.Entries)
	}

	entries := make([]E, 0, ref.Entries)

	for line := range bytes.Lines(data) {
		entry, key, err := decodeLine[E](list, line)
		if err != nil {
			return nil, fmt.Errorf("entry %d of a part: %w", len(entries), err)
		}

		if key <= prev {
			return nil, corruptList(list, "entry %d of a part: the keys are not sorted and unique", len(entries))
		}

		prev = key

		entries = append(entries, entry)
	}

	return entries, nil
}

// decodeLine returns the entry of line and its blob key.
func decodeLine[E partEntry](list listName, line []byte) (E, string, error) {
	var none, entry E

	if err := json.Unmarshal(line, &entry); err != nil {
		return none, "", corruptList(list, "a line is not a JSON object of the list")
	}

	form, err := encodeLine(entry)
	if err != nil || !bytes.Equal(form, line) {
		return none, "", corruptList(list, "a line does not have the form of the writer")
	}

	if err := entry.check(); err != nil {
		return none, "", fmt.Errorf("list %q of the backup: %w: %w", string(list), err, ErrCorrupt)
	}

	key, err := entry.orderKey()
	if err != nil {
		return none, "", fmt.Errorf("list %q of the backup: %w: %w", string(list), err, ErrCorrupt)
	}

	return entry, key, nil
}

// partKey returns the key of part number of list under the attempt p. The
// first part has the number 1.
func partKey(p attemptPrefix, list listName, number int) (blob.Key, error) {
	dir, ok := list.dir()
	if !ok || number < 1 {
		return "", corruptList(list, "no part %d", number)
	}

	return p.key(fmt.Sprintf("lists/%s/%05d.jsonl", dir, number))
}

// listReader reads one list part after part. It holds one part in memory. Its
// use of a part is on the same bytes that it checked, so a change of the
// target between the check and the use has no effect.
type listReader[E partEntry] struct {
	target blob.Store
	prefix attemptPrefix
	list   listName
	prev   string
	parts  listParts
	page   []E
	sum    int64
	read   int
}

// newListReader returns the reader of the list of parts. It checks the numbers
// of parts before it reads an object.
func newListReader[E partEntry](
	target blob.Store, prefix attemptPrefix, list listName, parts listParts, limits backupLimits,
) (*listReader[E], error) {
	if target == nil {
		return nil, fmt.Errorf("read the list %q of a backup: %w", string(list), ErrMissingDependency)
	}

	if err := parts.check(list, limits); err != nil {
		return nil, err
	}

	return &listReader[E]{
		target: target, prefix: prefix, list: list, prev: "", parts: parts, page: nil, sum: 0, read: 0,
	}, nil
}

// nextPage returns the entries of the next part, and no entry after the last
// one. The entries are valid until the next call.
func (r *listReader[E]) nextPage(ctx context.Context) ([]E, error) {
	if r.read == len(r.parts.Parts) {
		if r.sum != r.parts.Bytes {
			return nil, corruptList(r.list, "the sizes have the sum %d, the manifest names %d", r.sum, r.parts.Bytes)
		}

		return nil, nil
	}

	ref := r.parts.Parts[r.read]

	key, err := partKey(r.prefix, r.list, r.read+1)
	if err != nil {
		return nil, err
	}

	// The read stops one byte after the size of the manifest, so a target that
	// sends bytes with no end costs no more than one part.
	data, err := readLimitedKey(ctx, r.target, key, ref.Size)
	if err != nil {
		return nil, fmt.Errorf("list %q of the backup: %w", string(r.list), err)
	}

	entries, err := decodePart[E](r.list, ref, r.prev, data)
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", key, err)
	}

	for _, entry := range entries {
		if entry.bytes() > math.MaxInt64-r.sum {
			return nil, corruptList(r.list, "the sum of the sizes is too large")
		}

		r.sum += entry.bytes()
	}

	r.prev, err = entries[len(entries)-1].orderKey()
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", key, err)
	}

	r.read++

	return entries, nil
}

// next returns the next entry, and false after the last one.
func (r *listReader[E]) next(ctx context.Context) (E, bool, error) {
	var none E

	if len(r.page) == 0 {
		page, err := r.nextPage(ctx)
		if err != nil {
			return none, false, err
		}

		if len(page) == 0 {
			return none, false, nil
		}

		r.page = page
	}

	entry := r.page[0]
	r.page = r.page[1:]

	return entry, true, nil
}

// readLimitedKey reads one part and checks its length before decoding it.
func readLimitedKey(ctx context.Context, store blob.Store, key blob.Key, size int64) ([]byte, error) {
	if size < 0 || size == math.MaxInt64 {
		return nil, fmt.Errorf("invalid part size %d: %w", size, ErrCorrupt)
	}

	r, err := store.Get(ctx, key)
	if errors.Is(err, blob.ErrNotFound) {
		return nil, fmt.Errorf("missing part %q: %w", key, ErrCorrupt)
	}
	if err != nil {
		return nil, fmt.Errorf("open part %q: %w", key, err)
	}

	data, readErr := io.ReadAll(io.LimitReader(r, size+1))
	if err := errors.Join(readErr, r.Close()); err != nil {
		return nil, fmt.Errorf("read part %q: %w", key, err)
	}

	if int64(len(data)) != size {
		return nil, fmt.Errorf("part %q does not match size %d: %w", key, size, ErrCorrupt)
	}

	return data, nil
}
