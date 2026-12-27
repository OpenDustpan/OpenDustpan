package checkout_test

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/internal/checkout"
	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
)

// packer makes a pack in the format SHA-256 with any objects.
type packer struct {
	t     testing.TB
	body  bytes.Buffer
	count uint32
}

func newPacker(tb testing.TB) *packer {
	tb.Helper()

	return &packer{t: tb, body: bytes.Buffer{}, count: 0}
}

// add adds an object and returns its ID.
func (p *packer) add(typ gitpack.Type, content string) string {
	p.t.Helper()
	p.entry(byte(typ), "", content)

	return objectID(typ, content)
}

// entry adds an entry of the pack. base comes before the compressed content.
func (p *packer) entry(typ byte, base, content string) {
	p.t.Helper()

	head := []byte{typ<<4 | byte(len(content)&0x0f)}
	for size := len(content) >> 4; size > 0; size >>= 7 {
		head[len(head)-1] |= 0x80
		head = append(head, byte(size&0x7f))
	}

	p.body.Write(head)
	p.body.WriteString(base)

	w := zlib.NewWriter(&p.body)
	if _, err := w.Write([]byte(content)); err != nil {
		p.t.Fatalf("deflate: %v", err)
	}

	if err := w.Close(); err != nil {
		p.t.Fatalf("deflate: %v", err)
	}

	p.count++
}

func objectID(typ gitpack.Type, content string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s %d\x00%s", typ, len(content), content))

	return hex.EncodeToString(sum[:])
}

// delta adds an object as a delta of the object base, so the reader keeps it in
// the spool. The delta has only new bytes.
func (p *packer) delta(typ gitpack.Type, base, baseText, content string) string {
	p.t.Helper()

	key, err := hex.DecodeString(base)
	if err != nil {
		p.t.Fatalf("ID %q: %v", base, err)
	}

	text := binary.AppendUvarint(nil, uint64(len(baseText)))
	text = binary.AppendUvarint(text, uint64(len(content)))

	for chunk := range slices.Chunk([]byte(content), 127) {
		text = binary.AppendUvarint(text, uint64(len(chunk)))
		text = append(text, chunk...)
	}

	const refDelta = 7

	p.entry(refDelta, string(key), string(text))

	return objectID(typ, content)
}

func (p *packer) blob(content string) string {
	p.t.Helper()

	return p.add(gitpack.Blob, content)
}

// item is one entry of a tree.
type item struct{ mode, name, id string }

func (p *packer) tree(items ...item) string {
	p.t.Helper()

	return p.add(gitpack.Tree, treeText(p.t, items...))
}

func treeText(tb testing.TB, items ...item) string {
	tb.Helper()

	var b bytes.Buffer

	for _, i := range items {
		key, err := hex.DecodeString(i.id)
		if err != nil {
			tb.Fatalf("ID %q: %v", i.id, err)
		}

		b.WriteString(i.mode + " " + i.name + "\x00")
		b.Write(key)
	}

	return b.String()
}

func (p *packer) commit(tree string) string {
	p.t.Helper()

	return p.add(gitpack.Commit, "tree "+tree+"\nauthor a <a@example.com> 1 +0000\n\nmessage\n")
}

// pack returns the complete pack.
func (p *packer) pack() []byte {
	b := binary.BigEndian.AppendUint32([]byte("PACK"), 2)
	b = binary.BigEndian.AppendUint32(b, p.count)
	b = append(b, p.body.Bytes()...)
	sum := sha256.Sum256(b)

	return append(b, sum[:]...)
}

// sourceOf returns the source that a server records for pack.
func sourceOf(commit string, format gitpack.Format, pack []byte) checkout.Source {
	sum := sha256.Sum256(pack)

	return checkout.Source{
		Commit: commit, Format: format, PackSHA256: hex.EncodeToString(sum[:]), PackSize: int64(len(pack)),
	}
}

// target is an empty directory for one checkout, with the directory around it.
type target struct {
	root *os.Root
	path string
	// outer holds the directory and nothing else.
	outer string
}

func newTarget(tb testing.TB) target {
	tb.Helper()

	outer := tb.TempDir()
	path := filepath.Join(outer, "code")

	if err := os.Mkdir(path, 0o700); err != nil {
		tb.Fatalf("make the directory: %v", err)
	}

	root, err := os.OpenRoot(path)
	if err != nil {
		tb.Fatalf("open the directory: %v", err)
	}

	tb.Cleanup(func() {
		if err := root.Close(); err != nil {
			tb.Errorf("close the directory: %v", err)
		}
	})

	return target{root: root, path: path, outer: outer}
}

// readFile reads a file below a directory of the test. Its name can have any
// bytes.
func readFile(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("open the directory: %w", err)
	}

	b, err := root.ReadFile(filepath.Base(path))

	return b, errors.Join(err, root.Close())
}

// files returns each path below dir with its mode and its content or target.
func files(tb testing.TB, dir string) map[string]string {
	tb.Helper()

	got := map[string]string{}

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}

		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}

		var content []byte

		switch {
		case info.Mode().IsRegular():
			content, err = readFile(path)
		case info.Mode()&fs.ModeSymlink != 0:
			var link string

			link, err = os.Readlink(path)
			content = []byte(link)
		default:
		}

		name, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return fmt.Errorf("%s: %w", path, relErr)
		}

		mode := info.Mode().String()
		if info.Mode()&fs.ModeSymlink != 0 {
			// The mode bits of a link differ between Linux and macOS.
			mode = "link"
		}

		got[name] = mode + " " + string(content)

		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}

		return nil
	})
	if err != nil {
		tb.Fatalf("read the files: %v", err)
	}

	return got
}

// spool returns an empty spool file.
func spool(tb testing.TB) *os.File {
	tb.Helper()

	f, err := os.Create(filepath.Join(tb.TempDir(), "spool"))
	if err != nil {
		tb.Fatalf("make the spool: %v", err)
	}

	tb.Cleanup(func() {
		if err := f.Close(); err != nil {
			tb.Errorf("close the spool: %v", err)
		}
	})

	return f
}

func input(tb testing.TB, s checkout.Source, pack io.ReaderAt) checkout.Input {
	tb.Helper()

	return checkout.Input{Source: s, Pack: pack, Spool: spool(tb)}
}

// write writes the commit of the pack of p to a new directory.
func write(tb testing.TB, p *packer, commit string, l checkout.Limits) (map[string]string, error) {
	tb.Helper()

	pack := p.pack()
	to := newTarget(tb)

	_, err := checkout.Write(
		tb.Context(),
		input(tb, sourceOf(commit, gitpack.SHA256, pack), bytes.NewReader(pack)),
		to.root,
		l,
	)

	// Nothing can be beside the directory.
	if beside := files(tb, to.outer); len(beside) != 1+len(files(tb, to.path)) {
		tb.Errorf("the checkout wrote outside its directory: %v", beside)
	}

	return files(tb, to.path), err
}
