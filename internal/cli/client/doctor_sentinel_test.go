package client_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli/client"
)

// doctorSentinel is a value that no output of doctor may show, in full, as
// its last eight characters or as its hash.
const doctorSentinel = "doctor-sentinel-7f3a9b2c"

// leakForm answers the form of value that text holds, or "".
func leakForm(text, value string) string {
	sum := sha256.Sum256([]byte(value))

	for form, want := range map[string]string{
		"the value":             value,
		"its last 8 characters": value[max(0, len(value)-8):],
		"its SHA-256":           hex.EncodeToString(sum[:]),
	} {
		if strings.Contains(text, want) {
			return form
		}
	}

	return ""
}

// TestDoctorNeverShowsASentinel proves that doctor never shows a sentinel
// value, its last eight characters or its hash in its report or its error:
// for a malformed and a valid database URL, a key file path, an admin token
// file path, a blob directory, a backup target, a configuration file path and
// a refused setting.
func TestDoctorNeverShowsASentinel(t *testing.T) {
	dir := t.TempDir()

	cases := []struct {
		name string
		env  map[string]string
		args []string
	}{
		{
			name: "malformed database URL",
			env:  nil,
			args: []string{"--database", "postgres://app:pw@" + doctorSentinel + "@db.example/app?sslmode=verify-full"},
		},
		{
			name: "valid database URL with a password",
			env:  nil,
			args: []string{"--database", "postgres://app:" + doctorSentinel + "@db.example/app?sslmode=verify-full"},
		},
		{
			name: "key file path",
			env:  nil,
			args: []string{"--key-encryption-key-file", filepath.Join(dir, doctorSentinel+".key")},
		},
		{
			name: "admin token file path",
			env:  map[string]string{"DUSTPAN_ADMIN_TOKEN_FILE": filepath.Join(dir, doctorSentinel+"tokens")},
			args: nil,
		},
		{
			name: "blob directory",
			env:  nil,
			args: []string{"--blob-dir", filepath.Join(dir, doctorSentinel)},
		},
		{
			name: "backup target",
			env:  nil,
			args: []string{"--backup-target", "dir:" + filepath.Join(dir, doctorSentinel)},
		},
		{
			name: "configuration file path",
			env:  nil,
			args: []string{"--config", filepath.Join(dir, doctorSentinel+".yaml")},
		},
		{
			name: "log level",
			env:  nil,
			args: []string{"--log-level", doctorSentinel},
		},
		{
			name: "bad bool variable",
			env:  map[string]string{"DUSTPAN_ALLOW_PLAIN_HTTP": doctorSentinel},
			args: nil,
		},
		{
			name: "bad admin token",
			env:  map[string]string{"DUSTPAN_ADMIN_TOKEN": doctorSentinel},
			args: nil,
		},
		{
			name: "bad key variable",
			env:  map[string]string{"DUSTPAN_KEY_ENCRYPTION_KEY": doctorSentinel},
			args: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cleanDoctorEnv(t)

			for name, value := range tc.env {
				t.Setenv(name, value)
			}

			var stdout, stderr bytes.Buffer

			err := client.Doctor(t.Context(), tc.args, &stdout, &stderr, "v1.0.0")
			text := stdout.String() + stderr.String()
			if err != nil {
				text += err.Error()
			}

			if form := leakForm(text, doctorSentinel); form != "" {
				t.Errorf("doctor shows %s of the sentinel:\n%s", form, text)
			}
		})
	}
}

// TestDoctorSentinelFileIsNotAKey proves that a file whose path holds the
// sentinel does not show the path in the report of its mode or size.
func TestDoctorSentinelFileIsNotAKey(t *testing.T) {
	t.Setenv("DUSTPAN_KEY_ENCRYPTION_KEY", "")
	cleanDoctorEnv(t)

	path := filepath.Join(t.TempDir(), doctorSentinel+".key")
	if err := os.WriteFile(path, []byte(doctorKey), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	var stdout, stderr bytes.Buffer

	err := client.Doctor(t.Context(), []string{"--key-encryption-key-file", path}, &stdout, &stderr, "v1.0.0")
	text := stdout.String() + stderr.String()
	if err != nil {
		text += err.Error()
	}

	if form := leakForm(text, doctorSentinel); form != "" {
		t.Errorf("doctor shows %s of the sentinel:\n%s", form, text)
	}
}
