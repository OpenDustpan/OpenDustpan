package launcher_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// volume is a checkout volume and a private directory next to it.
type volume struct {
	root     *os.Root
	checkout string
	private  string
}

// sharedVolume returns a checkout volume and a private directory next to it.
func sharedVolume(t *testing.T) volume {
	t.Helper()

	base := t.TempDir()
	v := volume{root: nil, checkout: filepath.Join(base, "checkout"), private: filepath.Join(base, "private")}

	for _, d := range []string{v.checkout, v.private} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}

	if err := os.WriteFile(filepath.Join(v.private, "claim.key"), []byte("private key"), 0o600); err != nil {
		t.Fatalf("write the private file: %v", err)
	}

	root, err := os.OpenRoot(v.checkout)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the root: %v", closeErr)
		}
	})

	v.root = root

	return v
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func symlinkToPrivate(t *testing.T, checkout, private string) {
	t.Helper()

	if err := os.Symlink(filepath.Join(private, "claim.key"), filepath.Join(checkout, "result.json")); err != nil {
		t.Fatal(err)
	}
}

func symlinkInside(t *testing.T, checkout, _ string) {
	t.Helper()
	writeFile(t, filepath.Join(checkout, "real.json"), []byte("{}"))

	if err := os.Symlink("real.json", filepath.Join(checkout, "result.json")); err != nil {
		t.Fatal(err)
	}
}

func hardLink(t *testing.T, checkout, _ string) {
	t.Helper()
	writeFile(t, filepath.Join(checkout, "other.json"), []byte("{}"))

	if err := os.Link(filepath.Join(checkout, "other.json"), filepath.Join(checkout, "result.json")); err != nil {
		t.Fatal(err)
	}
}

func fifo(t *testing.T, checkout, _ string) {
	t.Helper()

	if err := syscall.Mkfifo(filepath.Join(checkout, "result.json"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func directory(t *testing.T, checkout, _ string) {
	t.Helper()

	if err := os.Mkdir(filepath.Join(checkout, "result.json"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func oversized(t *testing.T, checkout, _ string) {
	t.Helper()
	writeFile(t, filepath.Join(checkout, "result.json"), bytes.Repeat([]byte("a"), launcher.MaxSharedRead+1))
}

func parentLinkToPrivate(t *testing.T, checkout, private string) {
	t.Helper()

	if err := os.Symlink(private, filepath.Join(checkout, "logs")); err != nil {
		t.Fatal(err)
	}
}

func nothing(*testing.T, string, string) {}

// TestOperationSharedVolume sends each hostile file straight to the helper
// read: a symbolic link to the private volume, a link inside the volume, a hard
// link, a FIFO, a directory, an oversized file and a hostile name.
func TestOperationSharedVolume(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		file  string
		setUp func(t *testing.T, checkout, private string)
		want  launcher.SharedCheck
	}{
		{"symbolic link to the private volume", "result.json", symlinkToPrivate, launcher.SharedSymlink},
		{"symbolic link inside the volume", "result.json", symlinkInside, launcher.SharedSymlink},
		{"hard link", "result.json", hardLink, launcher.SharedHardLink},
		{"FIFO", "result.json", fifo, launcher.SharedNotRegular},
		{"directory", "result.json", directory, launcher.SharedNotRegular},
		{"oversized file", "result.json", oversized, launcher.SharedTooLarge},
		{"missing file", "result.json", nothing, launcher.SharedMissing},
		{
			"parent directory is a link to the private volume", "logs/claim.key", parentLinkToPrivate,
			launcher.SharedMissing,
		},
		{"name with a parent element", "../private/claim.key", nothing, launcher.SharedName},
		{"absolute name", "/etc/passwd", nothing, launcher.SharedName},
		{"name that is not clean", "logs/../result.json", nothing, launcher.SharedName},
		{"name with NUL", "result\x00.json", nothing, launcher.SharedName},
		{"empty name", "", nothing, launcher.SharedName},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			v := sharedVolume(t)
			tc.setUp(t, v.checkout, v.private)

			data, err := launcher.ReadShared(v.root, tc.file)
			if !errors.Is(err, launcher.ErrSharedRefused) || data != nil {
				t.Fatalf("ReadShared = %d bytes, %v; want ErrSharedRefused and no data", len(data), err)
			}

			if check, ok := launcher.SharedCheckOf(err); !ok || check != tc.want {
				t.Fatalf("check = %q (%t), want %q: %v", check, ok, tc.want, err)
			}
		})
	}
}

// TestOperationSharedVolumeReadsAFile proves that a regular file with one link
// at the limit is read, and that a nil root is refused.
func TestOperationSharedVolumeReadsAFile(t *testing.T) {
	t.Parallel()

	v := sharedVolume(t)
	root, checkout := v.root, v.checkout

	want := bytes.Repeat([]byte("b"), launcher.MaxSharedRead)
	writeFile(t, filepath.Join(checkout, "plan.json"), want)

	got, err := launcher.ReadShared(root, "plan.json")
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("ReadShared(16 MiB) = %d bytes, %v; want %d bytes", len(got), err, len(want))
	}

	if _, err = launcher.ReadShared(nil, "plan.json"); !errors.Is(err, launcher.ErrSharedRefused) {
		t.Fatalf("ReadShared(nil root) = %v, want ErrSharedRefused", err)
	}
}

// TestOperationFilesCheckout proves that a file that preparation writes to the
// checkout is visible to the next reader of the same volume, and that a
// checkout that holds a file before the first step is refused.
func TestOperationFilesCheckout(t *testing.T) {
	t.Parallel()

	v := sharedVolume(t)
	root, checkout := v.root, v.checkout

	if err := launcher.CheckEmptyCheckout(root); err != nil {
		t.Fatalf("CheckEmptyCheckout(empty) = %v", err)
	}

	writeFile(t, filepath.Join(checkout, ".terraform.lock.hcl"), []byte("generated"))

	got, err := launcher.ReadShared(root, ".terraform.lock.hcl")
	if err != nil || string(got) != "generated" {
		t.Fatalf("ReadShared(generated file) = %q, %v", got, err)
	}

	err = launcher.CheckEmptyCheckout(root)
	if code, ok := launcher.RefusalCodeOf(err); !ok || code != launcher.RefusedWorkspaceReuse {
		t.Fatalf("CheckEmptyCheckout(used) = %v, want %s", err, launcher.RefusedWorkspaceReuse)
	}

	if err = launcher.CheckEmptyCheckout(nil); !errors.Is(err, launcher.ErrPodRefused) {
		t.Fatalf("CheckEmptyCheckout(nil) = %v, want ErrPodRefused", err)
	}
}

// TestSharedChecks proves the list of checks.
func TestSharedChecks(t *testing.T) {
	t.Parallel()

	if got := len(launcher.SharedChecks()); got != 7 {
		t.Fatalf("checks = %d, want 7", got)
	}

	if _, ok := launcher.SharedCheckOf(errOther); ok {
		t.Fatal("SharedCheckOf(other error) = ok, want none")
	}
}
