package launcherfilestest

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

const fixtureName = "private.tf"

type unpackCase struct {
	name     string
	change   func(*stepchild.FileSet, []byte)
	tooLarge bool
}

// Run checks that the unpacker verifies the entire input before writing any file.
func Run(t *testing.T, unpacker stepchild.FileSetUnpacker) {
	t.Helper()

	for _, tc := range []unpackCase{
		{"valid", nil, false},
		{"digest", func(s *stepchild.FileSet, _ []byte) { s.Digest = fmt.Sprintf("sha256:%x", sha256.Sum256(nil)) }, false},
		{"size", func(s *stepchild.FileSet, _ []byte) { s.TarSize++ }, false},
		{"last byte", func(_ *stepchild.FileSet, b []byte) { b[len(b)-1] ^= 1 }, false},
		{"content limit", func(s *stepchild.FileSet, _ []byte) { s.Limits.Content = 1 }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t, unpacker)
		})
	}
}

func (tc unpackCase) run(t *testing.T, unpacker stepchild.FileSetUnpacker) {
	t.Helper()

	upload := Upload(t, map[string]string{fixtureName: "example"})
	set := &stepchild.FileSet{
		Digest:   fmt.Sprintf("sha256:%x", sha256.Sum256(upload.Manifest)),
		Manifest: upload.Manifest,
		TarSize:  int64(len(upload.Tar)),
		Limits:   stepchild.MaxFileSetLimits(),
	}
	if tc.change != nil {
		tc.change(set, upload.Tar)
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	err = unpacker.Unpack(set, bytes.NewReader(upload.Tar), root)
	if tc.change != nil {
		tc.checkRefusal(t, dir, err)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if got, readErr := root.ReadFile(fixtureName); readErr != nil || string(got) != "example" {
		t.Errorf("content = %q, error = %v", got, readErr)
	}
}

func (tc unpackCase) checkRefusal(t *testing.T, dir string, err error) {
	t.Helper()
	refusal, ok := errors.AsType[*stepchild.FileSetError](err)
	if err == nil || !ok || refusal == nil || refusal.TooLarge != tc.tooLarge ||
		strings.Contains(err.Error(), fixtureName) {
		t.Errorf("error = %v, want a refusal with TooLarge = %t and no path", err, tc.tooLarge)
	}
	if entries, readErr := os.ReadDir(dir); readErr != nil || len(entries) != 0 {
		t.Errorf("directory = %v, error = %v, want no writes", entries, readErr)
	}
}
