// Package launcherfilestest checks implementations of stepchild.FileSetUnpacker.
package launcherfilestest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/source/fileset"
)

// Archive holds both parts of a file set.
type Archive struct {
	Manifest []byte
	Tar      []byte
}

// Upload returns a manifest and a tar file for entries. A name that
// ends with * is a program, and a content that starts with -> is a link.
func Upload(tb testing.TB, entries map[string]string) Archive {
	tb.Helper()

	const regularMode = 0o644

	var archive, out bytes.Buffer

	zip := gzip.NewWriter(&archive)
	w := tar.NewWriter(zip)

	for name, body := range entries {
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: regularMode, Size: int64(len(body))}

		if program, ok := strings.CutSuffix(name, "*"); ok {
			hdr.Name, hdr.Mode = program, 0o755
		}

		if target, ok := strings.CutPrefix(body, "->"); ok {
			hdr.Typeflag, hdr.Linkname, hdr.Size, body = tar.TypeSymlink, target, 0, ""
		}

		if err := w.WriteHeader(hdr); err != nil {
			tb.Fatalf("write the header of %q: %v", name, err)
		}

		if _, err := io.WriteString(w, body); err != nil {
			tb.Fatalf("write %q: %v", name, err)
		}
	}

	if err := w.Close(); err != nil {
		tb.Fatalf("close the archive: %v", err)
	}

	if err := zip.Close(); err != nil {
		tb.Fatalf("close the archive: %v", err)
	}

	spool, err := os.CreateTemp(tb.TempDir(), "spool")
	if err != nil {
		tb.Fatalf("make the spool: %v", err)
	}

	set, err := fileset.Convert(&archive, spool, &out, fileset.Producer{Name: "tfe.upload", Version: "cv-1"},
		fileset.DefaultLimits())
	if err != nil {
		tb.Fatalf("convert the archive: %v", err)
	}

	if err = spool.Close(); err != nil {
		tb.Fatalf("close the spool: %v", err)
	}

	return Archive{Manifest: set.Manifest(), Tar: out.Bytes()}
}
