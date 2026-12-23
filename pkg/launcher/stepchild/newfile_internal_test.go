package stepchild

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestCheckNewFile sends each file that a create cannot make directly to the
// check of the open new file.
//
// Removal test: remove one condition of checkNewFile.
func TestCheckNewFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	good, wide, private := filepath.Join(dir, "good"), filepath.Join(dir, "wide"), filepath.Join(dir, "dir")

	err := errors.Join(
		os.WriteFile(good, nil, 0o600), os.WriteFile(wide, nil, 0o400), os.Mkdir(private, 0o700),
		os.Chmod(private, 0o600),
	)
	if err != nil {
		t.Fatalf("make the entries: %v", err)
	}

	var in IO

	in.Sys.Euid = os.Geteuid

	for path, want := range map[string]error{good: nil, wide: ErrFile, private: ErrFile} {
		f, err := os.Open(filepath.Clean(path))
		if err != nil {
			t.Fatalf("open: %v", err)
		}

		if got := checkNewFile(f, &in); !errors.Is(got, want) {
			t.Errorf("%s: checkNewFile = %v, want %v", filepath.Base(path), got, want)
		}

		other := in
		other.Sys.Euid = func() int { return os.Geteuid() + 1 }

		if got := checkNewFile(f, &other); !errors.Is(got, ErrFile) {
			t.Errorf("%s of another user: checkNewFile = %v, want ErrFile", filepath.Base(path), got)
		}

		if err = f.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	}
}
