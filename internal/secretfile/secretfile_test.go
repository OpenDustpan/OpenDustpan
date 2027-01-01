package secretfile_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/internal/secretfile"
)

// TestRead reads a private file at the limit and through a link in its
// directory, and refuses a file over the limit, a pipe with no writer and a
// link that leaves the directory. No error holds text of the file.
func TestRead(t *testing.T) {
	t.Parallel()

	dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "outside")

	err := errors.Join(
		os.WriteFile(filepath.Join(dir, "limit"), []byte(strings.Repeat("s", secretfile.MaxBytes)), 0o600),
		os.WriteFile(filepath.Join(dir, "over"), []byte(strings.Repeat("s", secretfile.MaxBytes+1)), 0o600),
		os.WriteFile(outside, []byte("sssss"), 0o600),
		os.Symlink("limit", filepath.Join(dir, "inside-link")),
		os.Symlink(outside, filepath.Join(dir, "outside-link")),
		syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600),
	)
	if err != nil {
		t.Fatalf("make the files: %v", err)
	}

	for _, name := range []string{"limit", "inside-link"} {
		raw, readErr := secretfile.Read(filepath.Join(dir, name), "THE_SETTING")
		if readErr != nil || len(raw) != secretfile.MaxBytes {
			t.Errorf("%s: %d bytes, %v; want the file", name, len(raw), readErr)
		}
	}

	for name, want := range map[string]error{
		"over": secretfile.ErrTooLarge, "pipe": secretfile.ErrNotRegular, "outside-link": nil, "missing": os.ErrNotExist,
	} {
		raw, err := secretfile.Read(filepath.Join(dir, name), "THE_SETTING")
		if err == nil || raw != nil || (want != nil && !errors.Is(err, want)) {
			t.Errorf("%s: %d bytes, %v; want %v", name, len(raw), err, want)

			continue
		}

		if !strings.HasPrefix(err.Error(), "THE_SETTING: ") || strings.Contains(err.Error(), "sssss") {
			t.Errorf("%s: %v, want the setting first and no text of the file", name, err)
		}
	}
}

// TestReadRefusesASharedFile refuses a file that only the group or only the others
// can access, for each kind of access.
func TestReadRefusesASharedFile(t *testing.T) {
	t.Parallel()

	for _, mode := range []os.FileMode{0o640, 0o620, 0o610, 0o604, 0o602, 0o601} {
		path := filepath.Join(t.TempDir(), "file")
		if err := errors.Join(os.WriteFile(path, []byte("sssss"), 0o600), os.Chmod(path, mode)); err != nil {
			t.Fatalf("make the file: %v", err)
		}

		if raw, err := secretfile.Read(path, "THE_SETTING"); !errors.Is(err, secretfile.ErrPermissions) || raw != nil {
			t.Errorf("mode %04o: %d bytes, %v; want ErrPermissions", mode, len(raw), err)
		}
	}
}

// TestTrimLineEnd removes one line ending only.
func TestTrimLineEnd(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ text, want string }{
		{"", ""},
		{"a", "a"},
		{"a\n", "a"},
		{"a\r\n", "a"},
		{"a\r", "a\r"},
		{"a\n\n", "a\n"},
		{" a ", " a "},
		{"a\r\r\n", "a\r"},
	} {
		if got := secretfile.TrimLineEnd(tc.text); got != tc.want {
			t.Errorf("trim %q: %q, want %q", tc.text, got, tc.want)
		}
	}
}
