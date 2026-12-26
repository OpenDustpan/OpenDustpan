// Package fileset holds the exact form of a file set: the files of a job that
// has no git commit. A file set is a manifest, one JSON document in the
// canonical form of RFC 8785, and a tar file. The digest of the manifest pins
// both, because the manifest holds the hash of the tar file and of each file.
// The same content from the same producer gives the same bytes.
//
// Convert makes a file set from an archive of an untrusted client. Read checks
// a manifest against its digest. Set.Unpack checks the tar file against the
// manifest and writes the files.
package fileset

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/internal/jcs"
)

var (
	// ErrArchive reports an archive that Convert refuses. The text names an
	// entry by its number in the archive, never by its path.
	ErrArchive = errors.New("the archive is not valid")
	// ErrCorrupt reports a manifest or a tar file that breaks a rule of the
	// format, or that does not match its digest or its manifest.
	ErrCorrupt = errors.New("the file set is corrupt")
	// ErrLimit reports an archive or a file set above a limit.
	ErrLimit = errors.New("the file set is too large")
)

const (
	schemaVersion = 1
	mediaType     = "application/vnd.opendustpan.file-set.manifest.v1+json"
	digestPrefix  = "sha256:"
)

// entryMode is the kind of an entry. A file set keeps no other permission bit.
type entryMode string

// Modes.
const (
	modeFile       entryMode = "file"
	modeExecutable entryMode = "executable"
	modeSymlink    entryMode = "symlink"
)

// entry is one file or one symbolic link.
type entry struct {
	Path string
	Mode entryMode
	// Size and SHA256 describe the content of a file. A link has none.
	Size   int64
	SHA256 string
	// Target is the target of a link. A file has none.
	Target string
}

// Producer names the code that made a file set.
type Producer struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Limits bounds a file set. A limit of 0 allows nothing.
type Limits struct {
	// Manifest is the size of the manifest in bytes.
	Manifest int64
	// Content is the sum of the sizes of all files in bytes.
	Content int64
	// File is the size of one file in bytes.
	File int64
	// Entries is the number of files, links and directories.
	Entries int
}

// The default limits.
const (
	defaultManifest = 4 << 20
	defaultContent  = 64 << 20
	defaultFile     = 16 << 20
	defaultEntries  = 10_000
)

// DefaultLimits returns the limits of a runner pool that sets none.
func DefaultLimits() Limits {
	return Limits{
		Manifest: defaultManifest, Content: defaultContent, File: defaultFile, Entries: defaultEntries,
	}
}

// tar returns the largest size of a tar file with these limits. It bounds each
// term, so that no limit makes the sum negative.
func (l Limits) tar() int64 {
	const (
		maxContent = 1 << 50
		maxEntries = 1 << 30
	)

	content := min(max(l.Content, 0), maxContent)
	entries := min(max(int64(l.Entries), 0), maxEntries)

	return content + entries*maxEntryOverhead + endSize
}

// Set is a file set whose manifest passed every check. Only Convert and Read
// make one.
type Set struct {
	digest   string
	manifest []byte
	entries  []entry
	// dirs holds each parent directory of an entry, a parent before its child.
	dirs []string
	tar  blobRef
}

// Digest returns the name of the file set: "sha256:" and the hash of the
// manifest.
func (s *Set) Digest() string { return s.digest }

// Manifest returns a copy of the canonical manifest.
func (s *Set) Manifest() []byte { return bytes.Clone(s.manifest) }

// TarSize returns the size of the tar file in bytes.
func (s *Set) TarSize() int64 { return s.tar.Size }

// TarSHA256 returns the SHA-256 of the tar file in lowercase hex. Two file sets
// with the same files have the same value.
func (s *Set) TarSHA256() string { return s.tar.SHA256 }

// blobRef pins the plain bytes of the tar file.
type blobRef struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// mount is a place for another snapshot. No code makes one, so the manifest has
// an empty list, and Read refuses a list with a mount.
type mount struct{}

// manifest is the wire form of the manifest.
type manifest struct {
	MediaType     string          `json:"mediaType"`
	Producer      Producer        `json:"producer"`
	Entries       json.RawMessage `json:"entries"`
	Mounts        []mount         `json:"mounts"`
	Tar           blobRef         `json:"tar"`
	SchemaVersion int             `json:"schemaVersion"`
}

// manifestEntry is the wire form of an entry. Size is a pointer, because an
// empty file has the size 0 and a link has no size.
type manifestEntry struct {
	Size   *int64    `json:"size,omitempty"`
	Path   string    `json:"path"`
	Mode   entryMode `json:"mode"`
	SHA256 string    `json:"sha256,omitempty"`
	Target string    `json:"target,omitempty"`
}

// encode returns the canonical manifest of entries.
func encode(p Producer, entries []entry, tar blobRef) ([]byte, error) {
	list := make([]manifestEntry, 0, len(entries))

	for _, e := range entries {
		if e.Mode == modeSymlink {
			list = append(list, manifestEntry{Size: nil, Path: e.Path, Mode: e.Mode, SHA256: "", Target: e.Target})

			continue
		}

		list = append(list, manifestEntry{Size: &e.Size, Path: e.Path, Mode: e.Mode, SHA256: e.SHA256, Target: ""})
	}

	rawEntries, err := marshal(list)
	if err != nil {
		return nil, fmt.Errorf("encode the entries: %w", err)
	}

	raw, err := marshal(manifest{
		MediaType: mediaType, Producer: p, Entries: rawEntries, Mounts: []mount{}, Tar: tar,
		SchemaVersion: schemaVersion,
	})
	if err != nil {
		return nil, fmt.Errorf("encode the manifest: %w", err)
	}

	out, err := jcs.Canonical(raw)
	if err != nil {
		return nil, fmt.Errorf("encode the manifest: %w", err)
	}

	return out, nil
}

// marshal writes "<", ">" and "&" as they are. json.Marshal writes six bytes for
// each one, which the canonical form does not have.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encode JSON: %w", err)
	}

	return buf.Bytes(), nil
}

// Read returns the file set whose manifest has the digest digest. It returns
// ErrCorrupt for a manifest that does not match the digest, that breaks a rule
// or that is not in the canonical form, and ErrLimit for a limit.
func Read(raw []byte, digest string, l Limits) (*Set, error) {
	if int64(len(raw)) > l.Manifest {
		return nil, tooLargeManifest(l)
	}

	if digestOf(raw) != digest {
		return nil, fmt.Errorf("%w: the manifest does not match the digest", ErrCorrupt)
	}

	m, items, err := decode(raw, l)
	if err != nil {
		return nil, err
	}

	t, err := newTree(ErrCorrupt, items, l)
	if err != nil {
		return nil, err
	}

	entries := entriesOf(items)
	if m.Tar.Size != tarSize(entries) || !validHash(m.Tar.SHA256) {
		return nil, fmt.Errorf("%w: the manifest does not describe its tar file", ErrCorrupt)
	}

	// The canonical form is the only form. This compare also refuses a
	// duplicate name, and a field that does not belong to the mode of its entry.
	again, err := encode(m.Producer, entries, m.Tar)
	if err != nil {
		return nil, err
	}

	if !bytes.Equal(again, raw) {
		return nil, fmt.Errorf("%w: the manifest is not in the canonical form", ErrCorrupt)
	}

	return &Set{digest: digest, manifest: again, entries: entries, dirs: t.sortedDirs(), tar: m.Tar}, nil
}

// decode reads the fields of a manifest and the values that no later step
// checks.
func decode(raw []byte, l Limits) (manifest, []item, error) {
	var m manifest
	if err := strict(raw).Decode(&m); err != nil {
		// The error of the decoder can hold text of the manifest.
		return m, nil, fmt.Errorf("%w: the manifest does not have the form of a manifest", ErrCorrupt)
	}

	if m.SchemaVersion != schemaVersion || m.MediaType != mediaType {
		return m, nil, fmt.Errorf("%w: unknown version or media type of the manifest", ErrCorrupt)
	}

	if len(m.Mounts) != 0 {
		return m, nil, fmt.Errorf("%w: the manifest has a mount, which this version does not know", ErrCorrupt)
	}

	if !m.Producer.valid() {
		return m, nil, fmt.Errorf("%w: the producer is not valid", ErrCorrupt)
	}

	items, err := decodeEntries(m.Entries, l)

	return m, items, err
}

// decodeEntries reads one entry at a time, so that a small manifest of many
// empty entries does not take more memory than the limit allows.
func decodeEntries(raw []byte, l Limits) ([]item, error) {
	bad := func() ([]item, error) {
		return nil, fmt.Errorf("%w: the entries do not have the form of entries", ErrCorrupt)
	}

	dec := strict(raw)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return bad()
	}

	var items []item

	for dec.More() {
		if len(items) >= l.Entries {
			return nil, tooManyEntries(l)
		}

		var e manifestEntry
		if err := dec.Decode(&e); err != nil {
			return bad()
		}

		var size int64
		if e.Size != nil {
			size = *e.Size
		}

		items = append(items, item{
			Path: e.Path, Mode: e.Mode, Size: size, SHA256: e.SHA256, Target: e.Target,
			number: len(items) + 1, offset: 0,
		})
	}

	return items, nil
}

func strict(raw []byte) *json.Decoder {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	return dec
}

func digestOf(raw []byte) string {
	sum := sha256.Sum256(raw)

	return digestPrefix + hex.EncodeToString(sum[:])
}

// errRead stands for the error that a source remembers.
var errRead = errors.New("the read failed")

// source remembers the error of its reader, so that a caller can tell a
// failed read from data that is not valid.
type source struct {
	r   io.Reader
	err error
}

func (s *source) Read(p []byte) (int, error) {
	// io.ReadFull drops an error that comes with the last bytes. So the error
	// stays for each later read.
	if s.err != nil {
		return 0, errRead
	}

	n, err := s.r.Read(p)

	// Only io.EOF itself is the end. An error that wraps it is a failed read, so
	// the caller gets an error that wraps nothing and takes the cause from err.
	switch err {
	case nil:
		return n, nil
	case io.EOF:
		return n, io.EOF
	default:
		s.err = err

		return n, errRead
	}
}
