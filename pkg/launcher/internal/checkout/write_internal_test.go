package checkout

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"opendustpan.org/opendustpan/pkg/launcher/internal/gitpack"
)

// newText is the content of the only blob, and the target of each link.
const newText = "new"

// newFile returns a pack with one blob and the ID of the blob.
func newFile(t *testing.T) (*gitpack.Pack, string) {
	t.Helper()

	var b bytes.Buffer

	b.WriteString("PACK\x00\x00\x00\x02\x00\x00\x00\x01")
	b.WriteByte(byte(gitpack.Blob)<<4 | byte(len(newText)))

	w := zlib.NewWriter(&b)
	if _, err := w.Write([]byte(newText)); err != nil {
		t.Fatalf("deflate: %v", err)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("deflate: %v", err)
	}

	sum := sha256.Sum256(b.Bytes())
	b.Write(sum[:])

	raw := b.Bytes()

	p, err := gitpack.Read(
		t.Context(),
		gitpack.Input{Data: bytes.NewReader(raw), Size: int64(len(raw)), Format: gitpack.SHA256},
		nil,
		gitpack.Limits{Objects: 1, Inflated: 10, Delta: 0},
	)
	if err != nil {
		t.Fatalf("read the pack: %v", err)
	}

	id := sha256.Sum256([]byte("blob 3\x00" + newText))

	return p, hex.EncodeToString(id[:])
}

// item returns an entry at the top.
func item(name, id string, k kind) entry {
	return entry{name: name, id: id, parent: top, depth: 0, length: len(name), kind: k}
}

// TestWriteLayer gives the writer a plan that newPlan would refuse, as if each
// check before the write failed.
func TestWriteLayer(t *testing.T) {
	t.Parallel()

	pack, id := newFile(t)

	for name, entries := range map[string][]entry{
		"a file above":              {item("../out", id, kindFile)},
		"an absolute file":          {item("/out", id, kindFile)},
		"a directory above":         {item("../out", "", kindDirectory)},
		"a module above":            {item("../out", "", kindModule)},
		"a link above":              {item("../out", id, kindLink)},
		"a file over a file":        {item("old", id, kindFile)},
		"a file over a link":        {item("link", id, kindFile)},
		"a file through a link":     {item("link/out", id, kindFile)},
		"a directory over another":  {item("dir", "", kindDirectory)},
		"a directory over a link":   {item("link", "", kindDirectory)},
		"a link over a file":        {item("old", id, kindLink)},
		"two files with one name":   {item("f", id, kindFile), item("f", id, kindExecutable)},
		"two directories, one name": {item("d", "", kindDirectory), item("d", "", kindModule)},
	} {
		checkRefusal(t, name, &plan{pack: pack, entries: entries})
	}
}

// checkRefusal checks that the write of p fails, that nothing is outside the
// directory, and that the entries that were there stay.
func checkRefusal(t *testing.T, name string, p *plan) {
	t.Helper()

	outer := t.TempDir()
	dir := filepath.Join(outer, "code")

	err := errors.Join(
		os.Mkdir(dir, 0o700), os.Mkdir(filepath.Join(dir, "dir"), 0o700),
		os.WriteFile(filepath.Join(dir, "old"), []byte("old"), 0o600), os.Symlink("..", filepath.Join(dir, "link")),
	)
	if err != nil {
		t.Fatalf("make the files: %v", err)
	}

	if err = p.write(t.Context(), openRoot(t, dir)); err == nil {
		t.Errorf("%s: write = nil, want an error", name)
	}

	beside, err := os.ReadDir(outer)
	if err != nil || len(beside) != 1 {
		t.Errorf("%s: the directory around has %v, %v", name, beside, err)
	}

	old, err := fs.ReadFile(os.DirFS(dir), "old")
	if err != nil || string(old) != "old" {
		t.Errorf("%s: the old file = %q, %v", name, old, err)
	}

	if link, err := os.Readlink(filepath.Join(dir, "link")); err != nil || link != ".." {
		t.Errorf("%s: the old link = %q, %v", name, link, err)
	}
}

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open the directory: %v", err)
	}

	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Errorf("close the directory: %v", err)
		}
	})

	return root
}

// TestLinksAreLast gives a link and a file below it. The writer makes the file
// first, so it cannot go through the link.
func TestLinksAreLast(t *testing.T) {
	t.Parallel()

	pack, id := newFile(t)
	dir := t.TempDir()

	root := openRoot(t, dir)
	err := (&plan{pack: pack, entries: []entry{
		item("l", id, kindLink), item("l/f", id, kindFile), item(newText, "", kindDirectory),
	}}).write(t.Context(), root)
	if err == nil {
		t.Error("write = nil, want an error")
	}

	if got, err := os.ReadDir(filepath.Join(dir, newText)); err != nil || len(got) != 0 {
		t.Errorf("the writer followed a link: %v, %v", got, err)
	}
}

// TestWriteStops has a plan that reads nothing, so only the writer can see the end
// of the context.
func TestWriteStops(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	dir := t.TempDir()
	p := &plan{pack: nil, entries: []entry{item("d", "", kindDirectory)}}

	if err := p.write(ctx, openRoot(t, dir)); !errors.Is(err, context.Canceled) {
		t.Errorf("write = %v, want context.Canceled", err)
	}

	if got, err := os.ReadDir(dir); err != nil || len(got) != 0 {
		t.Errorf("the writer made %v, %v", got, err)
	}
}

// TestErrorText has names that a terminal could run, on each call of the writer.
func TestErrorText(t *testing.T) {
	t.Parallel()

	pack, id := newFile(t)
	name := "\x1b]0;x\a\n" + strings.Repeat("\x01", 240)

	for _, k := range []kind{kindFile, kindDirectory, kindModule, kindLink} {
		p := &plan{pack: pack, entries: []entry{item(name, id, k), item(name, id, k)}}

		err := p.write(t.Context(), openRoot(t, t.TempDir()))
		if !errors.Is(err, fs.ErrExist) {
			t.Fatalf("write = %v, want ErrExist", err)
		}

		if text := fmt.Sprint(err); strings.ContainsAny(text, "\x1b\x01\a\n") || len(text) > 900 {
			t.Errorf("the text of the error has %d bytes: %q", len(text), text)
		}
	}
}

// TestIgnorable compares the table with the parts of the property that the package
// unicode has.
func TestIgnorable(t *testing.T) {
	t.Parallel()

	for r := rune(0); r <= unicode.MaxRune; r++ {
		part := unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
		if part && !ignorable.MatchString(string(r)) {
			t.Errorf("%U is ignorable = false, want true", r)
		}
	}

	for _, r := range "\u00ad\u061c\u180e\u200b\u200c\u200f\u202a\u202e\u2060\u206a\u206f\ufeff\U0001bca0\U0001d17a\U000e0001" {
		if !ignorable.MatchString(string(r)) {
			t.Errorf("%U is ignorable = false, want true", r)
		}
	}

	for _, r := range ".gitGIT~1\u200a\u2010\u2029\u202f\u0600\ufff9" {
		if ignorable.MatchString(string(r)) {
			t.Errorf("%U is ignorable = true, want false", r)
		}
	}
}

// TestQuote proves that a name in an error is ASCII with no control character, also
// when the cut of a long name is inside a character.
func TestQuote(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"a\u3164\ufe0f\u0430\x1b", strings.Repeat("\u0430\u3164", maxQuoted)} {
		for _, b := range []byte(quote(name)) {
			if b < ' ' || b > '~' {
				t.Fatalf("quote(%q) has the byte %#x, want printable ASCII", name, b)
			}
		}
	}
}
