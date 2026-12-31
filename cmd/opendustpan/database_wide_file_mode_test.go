package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// wideModeEnv is the variable of the opt-out for a wide database file.
const wideModeEnv = "DUSTPAN_DATABASE_ALLOW_WIDE_FILE_MODE"

// serveRefusalDeadline bounds a serve call that must refuse.
const serveRefusalDeadline = 15 * time.Second

// wideDatabaseMode is the mode of an install that an earlier build made.
const wideDatabaseMode os.FileMode = 0o644

// widenDatabase seeds the database file at path and makes it readable by the
// group and others, as an older install or a volume with fixed permissions
// has it.
func widenDatabase(t *testing.T, path string) {
	t.Helper()

	seedMainKey(t, path, []byte(testKeyString))

	if err := os.Chmod(path, wideDatabaseMode); err != nil {
		t.Fatalf("chmod: %v", err)
	}
}

func requireHolds(t *testing.T, text string, wants ...string) {
	t.Helper()

	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("text does not hold %q:\n%s", want, text)
		}
	}
}

func TestServeRefusesWideDatabaseFileAndNamesTheFix(t *testing.T) {
	t.Setenv(wideModeEnv, "")
	setServeEnv(t, testKeyBase64())

	// The store names the resolved path of the file that it checks, and on
	// some hosts the temporary directory is under a link (on macOS, /var
	// links to /private/var).
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir: %v", err)
	}

	path := filepath.Join(dir, "dustpan.db")
	widenDatabase(t, path)

	// A regression that lets serve start would block it. The deadline makes
	// serve return after a few seconds, and then the test fails at once.
	ctx, cancel := context.WithTimeout(t.Context(), serveRefusalDeadline)
	defer cancel()

	err = serve(ctx, []string{"--database", "sqlite:" + path, "--listen", "127.0.0.1:0"}, io.Discard)
	if err == nil {
		t.Fatal("serve started on a database file with mode 0644, want a refusal")
	}

	requireHolds(t, err.Error(), "--database", "run chmod 600", "mount permissions")

	if strings.Contains(err.Error(), path) {
		t.Errorf("the refusal shows the path, which can be a secret: %v", err)
	}
}

func TestServeAllowsWideDatabaseFileWithTheFlag(t *testing.T) {
	t.Setenv(wideModeEnv, "")
	setServeEnv(t, testKeyBase64())

	path := filepath.Join(t.TempDir(), "dustpan.db")
	widenDatabase(t, path)

	logs, err := startServerLogs(t,
		"--database", "sqlite:"+path, "--listen", "127.0.0.1:0", "--database-allow-wide-file-mode")
	if err != nil {
		t.Fatalf("serve with the flag: %v", err)
	}

	// The warning names the file and the mode. The start log shows the setting.
	requireHolds(t, logs, "allows group or other access", `"file":"database file"`, `"mode":"0644"`,
		"database-allow-wide-file-mode")

	if strings.Contains(logs, path) {
		t.Errorf("the log shows the path of the database file:\n%s", logs)
	}

	info, statErr := os.Lstat(path)
	if statErr != nil || info.Mode().Perm() != wideDatabaseMode {
		t.Fatalf("database = %v, %v, want mode 0644: the server must not change it", info, statErr)
	}
}

func TestServeAllowsWideDatabaseFileWithTheVariable(t *testing.T) {
	t.Setenv(wideModeEnv, "true")
	setServeEnv(t, testKeyBase64())

	path := filepath.Join(t.TempDir(), "dustpan.db")
	widenDatabase(t, path)

	if err := startServer(t, "--database", "sqlite:"+path, "--listen", "127.0.0.1:0"); err != nil {
		t.Fatalf("serve with the variable: %v", err)
	}
}

func TestServeWithTheFlagStillRefusesASidecarFileThatIsNotRegular(t *testing.T) {
	t.Setenv(wideModeEnv, "")
	setServeEnv(t, testKeyBase64())

	path := filepath.Join(t.TempDir(), "dustpan.db")
	widenDatabase(t, path)

	if err := os.Mkdir(path+"-shm", 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	err := serve(
		t.Context(),
		[]string{
			"--database",
			"sqlite:" + path,
			"--listen",
			"127.0.0.1:0",
			"--database-allow-wide-file-mode",
		},
		io.Discard,
	)
	if err == nil || !strings.Contains(err.Error(), "must be regular files") {
		t.Fatalf("serve = %v, want the not-regular-file refusal", err)
	}
}
