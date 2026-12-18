package sqlite

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hardLinkedDatabase makes the database files with owner-only mode, adds a
// second hard link to the file with suffix, and answers the database path.
func hardLinkedDatabase(t *testing.T, suffix string) string {
	t.Helper()

	db := filepath.Join(t.TempDir(), "dustpan.db")

	writeMode(t, db, databaseFileMode)
	writeMode(t, db+suffix, databaseFileMode)

	if err := os.Link(db+suffix, filepath.Join(t.TempDir(), "other")); err != nil {
		t.Fatalf("link: %v", err)
	}

	return db
}

// Layer: the check of the files refuses a file with a second hard link, for
// each of the three files, with and without the opt-out for a wide mode.
func TestInspectFilesRefusesHardLinkedFiles(t *testing.T) {
	t.Parallel()

	policies := map[string]widePolicy{"refuse wide": refuseWide, "list wide": listWide}

	for _, suffix := range []string{"", walSuffix, shmSuffix} {
		for name, policy := range policies {
			t.Run("suffix "+suffix+" "+name, func(t *testing.T) {
				t.Parallel()

				db := hardLinkedDatabase(t, suffix)

				_, err := inspectFiles(policy, databaseFiles(db)...)
				if !errors.Is(err, ErrFileMode) || !strings.Contains(err.Error(), "2 hard links") ||
					!strings.Contains(err.Error(), db+suffix) {
					t.Fatalf("inspectFiles = %v, want ErrFileMode that names the path and 2 hard links", err)
				}
			})
		}
	}
}

// Layer: the prepare step and the public check refuse a hard-linked file,
// each without the help of the other layers.
func TestPrepareAndCheckRefuseHardLinkedFiles(t *testing.T) {
	t.Parallel()

	db := hardLinkedDatabase(t, "")

	if _, err := prepareDatabaseFile(db, listWide); !errors.Is(err, ErrFileMode) {
		t.Fatalf("prepareDatabaseFile = %v, want ErrFileMode", err)
	}

	if _, err := CheckFileModeAllowWide(db); !errors.Is(err, ErrFileMode) {
		t.Fatalf("CheckFileModeAllowWide = %v, want ErrFileMode", err)
	}

	if err := CheckFileMode(db); !errors.Is(err, ErrFileMode) {
		t.Fatalf("CheckFileMode = %v, want ErrFileMode", err)
	}
}

// A file with one link passes.
func TestInspectFilesAcceptsSingleLink(t *testing.T) {
	t.Parallel()

	db := filepath.Join(t.TempDir(), "dustpan.db")
	writeMode(t, db, databaseFileMode)

	if _, err := inspectFiles(refuseWide, databaseFiles(db)...); err != nil {
		t.Fatalf("inspectFiles = %v, want nil", err)
	}
}

// Layer: the errors on the start path hold the path quoted.
func TestStartPathErrorsQuoteTheHostilePath(t *testing.T) {
	t.Parallel()

	t.Run("open with no migration of a missing file", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), hostileName(), "dustpan.db")

		_, err := Open(t.Context(), path, WithoutMigrate())
		if err == nil {
			t.Fatal("Open = nil, want an error")
		}

		requireNoRawLineBreak(t, err.Error())
	})

	t.Run("stored kind of a missing file", func(t *testing.T) {
		t.Parallel()

		_, err := StoredKind(t.Context(), filepath.Join(t.TempDir(), hostileName(), "dustpan.db"))
		if err == nil {
			t.Fatal("StoredKind = nil, want an error")
		}

		requireNoRawLineBreak(t, err.Error())
	})

	t.Run("stat of a path under a file", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		file := filepath.Join(dir, hostileName())
		writeMode(t, file, databaseFileMode)

		_, err := followLinkChain(filepath.Join(file, "dustpan.db"))
		if err == nil {
			t.Fatal("followLinkChain = nil, want an error")
		}

		requireNoRawLineBreak(t, err.Error())
	})

	t.Run("too many links", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		loop := filepath.Join(dir, hostileName())

		if err := os.Symlink(loop, loop); err != nil {
			t.Fatalf("symlink: %v", err)
		}

		_, err := followLinkChain(loop)
		if !errors.Is(err, errTooManyLinks) {
			t.Fatalf("followLinkChain = %v, want errTooManyLinks", err)
		}

		requireNoRawLineBreak(t, err.Error())
	})
}

// unknownLinksInfo is a FileInfo whose Sys gives no link count.
type unknownLinksInfo struct{ os.FileInfo }

func (unknownLinksInfo) Sys() any { return nil }

// Layer: the link check fails closed when the platform gives no link count,
// and it refuses a hostile path without a raw line break.
func TestCheckLinkCountFailsClosed(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "dustpan.db")
	writeMode(t, path, databaseFileMode)

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}

	if checkErr := checkLinkCount(path, info); checkErr != nil {
		t.Fatalf("checkLinkCount of one link = %v, want nil", checkErr)
	}

	hostile := filepath.Join(t.TempDir(), hostileName())

	err = checkLinkCount(hostile, unknownLinksInfo{FileInfo: info})
	if err == nil {
		t.Fatal("checkLinkCount with no count = nil, want ErrFileMode")
	}

	if !errors.Is(err, ErrFileMode) {
		t.Fatalf("checkLinkCount with no count = %v, want ErrFileMode", err)
	}

	requireNoRawLineBreak(t, err.Error())
}
