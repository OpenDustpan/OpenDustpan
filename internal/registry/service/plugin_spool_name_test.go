package service_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/registry"
)

// spoolDirEntries returns the names in dir, or fails.
func spoolDirEntries(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read spool directory: %v", err)
	}

	names := make([]string, 0, len(entries))
	for _, en := range entries {
		names = append(names, en.Name())
	}

	return names
}

// spoolNameEnv returns a download environment whose spool files go to a
// directory that only this test uses.
func spoolNameEnv(t *testing.T) (*dlEnv, string) {
	t.Helper()

	clock := fixtureNow()
	e, _ := spoolEnv(t, 4, &clock)
	dir := t.TempDir()

	service.SetSpoolDir(e.svc, dir)

	return e, dir
}

// TestPluginDownload_SpoolKeepsNoName checks that the spool file of a plugin
// download has no name in its directory at any time: while the archive is open,
// after Close, and after a refused download. It fails when the remove of the
// spool name is skipped: the directory then holds the spool file.
func TestPluginDownload_SpoolKeepsNoName(t *testing.T) {
	t.Parallel()

	t.Run("guard: an open archive leaves no name, and Close leaves none", testSpoolNameOpenClose)
	t.Run("guard: a download with a corrupt digest leaves no name", testSpoolNameCorrupt)
	t.Run("guard: a canceled download leaves no name", testSpoolNameCanceled)
	t.Run("a spool directory that does not exist refuses the download", testSpoolNameMissingDir)
}

func testSpoolNameOpenClose(t *testing.T) {
	t.Parallel()

	e, dir := spoolNameEnv(t)

	got, err := dlOpen(t, e, dlRequest(acme))
	if err != nil {
		t.Fatalf("download: %v", err)
	}

	if names := spoolDirEntries(t, dir); len(names) != 0 {
		t.Fatalf("directory entries while the archive is open = %v, want none", names)
	}

	buf := make([]byte, 1)
	if n, rerr := got.Read(buf); n != 1 || rerr != nil {
		t.Fatalf("read of the open archive = %d, %v, want 1 byte", n, rerr)
	}

	if err = got.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if names := spoolDirEntries(t, dir); len(names) != 0 {
		t.Fatalf("directory entries after Close = %v, want none", names)
	}
}

func testSpoolNameCorrupt(t *testing.T) {
	t.Parallel()

	e, dir := spoolNameEnv(t)

	sum := hashOf(streamData())
	dlDropBlob(t, e, acme, sum)
	dlPutBlob(t, e, acme, sum, make([]byte, len(streamData())))

	if _, err := dlOpen(t, e, dlRequest(acme)); !errors.Is(err, service.ErrIntegrity) {
		t.Fatalf("download = %v, want ErrIntegrity", err)
	}

	if names := spoolDirEntries(t, dir); len(names) != 0 {
		t.Fatalf("directory entries after the refusal = %v, want none", names)
	}
}

func testSpoolNameCanceled(t *testing.T) {
	t.Parallel()

	e, dir := spoolNameEnv(t)

	ref, err := e.svc.ResolvePluginArchive(t.Context(), e.caller, dlRequest(acme))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err = e.svc.StreamPluginArchive(ctx, e.caller, ref); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled download = %v, want context.Canceled", err)
	}

	if names := spoolDirEntries(t, dir); len(names) != 0 {
		t.Fatalf("directory entries after the cancel = %v, want none", names)
	}
}

func testSpoolNameMissingDir(t *testing.T) {
	t.Parallel()

	e, dir := spoolNameEnv(t)
	service.SetSpoolDir(e.svc, dir+"/missing")

	got, err := dlOpen(t, e, dlRequest(acme))
	dlNoBytes(t, got)

	if err == nil || errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("download with a missing spool directory = %v, want a read failure", err)
	}
}
