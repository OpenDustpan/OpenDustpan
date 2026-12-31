package fileset_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source/fileset"
)

func producer() fileset.Producer { return fileset.Producer{Name: "test", Version: "1"} }

// member is one entry of an archive of a client.
type member struct {
	hdr  tar.Header
	body string
}

func file(name, body string) member {
	return member{tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(body))}, body}
}

func script(name, body string) member {
	m := file(name, body)
	m.hdr.Mode = 0o755

	return m
}

func dir(name string) member {
	return member{tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: 0o755}, ""}
}

func link(name, target string) member {
	return member{tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777}, ""}
}

// special returns an entry of a type that no file set has.
func special(typeflag byte) member {
	return member{tar.Header{Typeflag: typeflag, Name: "h", Linkname: "main.tf"}, ""}
}

func tarOf(tb testing.TB, members ...member) []byte {
	tb.Helper()

	var buf bytes.Buffer

	w := tar.NewWriter(&buf)
	for i := range members {
		m := &members[i]
		if err := w.WriteHeader(&m.hdr); err != nil {
			tb.Fatalf("WriteHeader(%q): %v", m.hdr.Name, err)
		}

		if _, err := io.WriteString(w, m.body); err != nil {
			tb.Fatalf("write %q: %v", m.hdr.Name, err)
		}
	}

	if err := w.Close(); err != nil {
		tb.Fatalf("close the tar writer: %v", err)
	}

	return buf.Bytes()
}

func gzipped(tb testing.TB, raw []byte) []byte {
	tb.Helper()

	var buf bytes.Buffer

	w := gzip.NewWriter(&buf)
	if _, err := w.Write(raw); err != nil {
		tb.Fatalf("gzip: %v", err)
	}

	if err := w.Close(); err != nil {
		tb.Fatalf("gzip: %v", err)
	}

	return buf.Bytes()
}

func archiveOf(tb testing.TB, members ...member) []byte {
	tb.Helper()

	return gzipped(tb, tarOf(tb, members...))
}

func closeIt(tb testing.TB, c io.Closer) {
	tb.Helper()

	if err := c.Close(); err != nil {
		tb.Errorf("Close: %v", err)
	}
}

func spool(tb testing.TB) *os.File {
	tb.Helper()

	f, err := os.CreateTemp(tb.TempDir(), "spool")
	if err != nil {
		tb.Fatalf("make the spool: %v", err)
	}

	tb.Cleanup(func() { closeIt(tb, f) })

	return f
}

func convert(tb testing.TB, archive []byte, l fileset.Limits) (*fileset.Set, []byte, error) {
	tb.Helper()

	var out bytes.Buffer

	set, err := fileset.Convert(bytes.NewReader(archive), spool(tb), &out, producer(), l)

	return set, out.Bytes(), err
}

func mustConvert(tb testing.TB, members ...member) (*fileset.Set, []byte) {
	tb.Helper()

	set, raw, err := convert(tb, archiveOf(tb, members...), fileset.DefaultLimits())
	if err != nil {
		tb.Fatalf("Convert: %v", err)
	}

	return set, raw
}

func openRoot(tb testing.TB) *os.Root {
	tb.Helper()

	// A parent of its own, so that a test can see a write outside the root.
	path := filepath.Join(tb.TempDir(), "root")
	if err := os.Mkdir(path, 0o700); err != nil {
		tb.Fatalf("make the root: %v", err)
	}

	root, err := os.OpenRoot(path)
	if err != nil {
		tb.Fatalf("OpenRoot: %v", err)
	}

	tb.Cleanup(func() { closeIt(tb, root) })

	return root
}

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:])
}

func digest(raw []byte) string { return "sha256:" + hashOf(raw) }

// sample is a tree with each kind of entry and each kind of header.
func sample() []member {
	long := "modules/" + string(bytes.Repeat([]byte("a"), 100)) + "/main.tf"

	// The longest path that needs no extended header.
	exact := "b/" + strings.Repeat("c", 98)

	return []member{
		file(exact, "exact"), file(exact+"c", "one more"),
		dir("modules"), dir("empty"),
		file("main.tf", "resource {}\n"), file("a-b", "x"), file("a/b", ""), script("run.sh", "#!/bin/sh\n"),
		file(long, "long"), file("modules/é.tf", "not ASCII"),
		link("modules/shared.tf", "../main.tf"), link("current", "modules"), link("far", long),
	}
}

func shuffled(members []member) []member {
	out := slices.Clone(members)
	slices.Reverse(out)

	for i := range out {
		out[i].hdr.ModTime = time.Unix(1_700_000_000, 0)
		out[i].hdr.Uid, out[i].hdr.Gid = 501, 20
		out[i].hdr.Uname, out[i].hdr.Gname = "someone", "staff"
	}

	return out
}
