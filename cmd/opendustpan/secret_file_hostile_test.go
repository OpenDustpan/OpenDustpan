package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/secretfile"
)

// TestSecretFileRefusesHostileFiles gives the read of a secret file a file
// that it must refuse: a file over the size limit, a directory, a named
// pipe, and a link that leaves the directory of the name. Each case fails
// the start, and no case waits for a writer. A file at the limit and a link
// inside the directory are read.
func TestSecretFileRefusesHostileFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outside := t.TempDir()

	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}

		return path
	}

	atLimit := write("at-limit", strings.Repeat("a", secretfile.MaxBytes))
	overLimit := write("over-limit", strings.Repeat("a", secretfile.MaxBytes+1))
	write("target", "from-the-target")

	if err := os.Symlink("target", filepath.Join(dir, "link-inside")); err != nil {
		t.Fatalf("symlink inside: %v", err)
	}

	secretOutside := filepath.Join(outside, "secret")
	if err := os.WriteFile(secretOutside, []byte("from-outside"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	if err := os.Symlink(secretOutside, filepath.Join(dir, "link-outside")); err != nil {
		t.Fatalf("symlink outside: %v", err)
	}

	if err := os.Mkdir(filepath.Join(dir, "a-directory"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := syscall.Mkfifo(filepath.Join(dir, "a-pipe"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	cases := []secretFileCase{
		{"a file at the limit", atLimit, strings.Repeat("a", secretfile.MaxBytes), nil, false},
		{"a link inside the directory", filepath.Join(dir, "link-inside"), "from-the-target", nil, false},
		{"a file over the limit", overLimit, "", secretfile.ErrTooLarge, true},
		{"a directory", filepath.Join(dir, "a-directory"), "", secretfile.ErrNotRegular, true},
		{"a named pipe", filepath.Join(dir, "a-pipe"), "", secretfile.ErrNotRegular, true},
		{"a link that leaves the directory", filepath.Join(dir, "link-outside"), "", nil, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			vars := map[string]string{ldapBindFileEnvVar: tc.path}

			got, err := secretFrom(envOf(vars), ldapBindEnvVar, ldapBindFileEnvVar, errNoLDAPPassword)
			checkSecretFileCase(t, string(got), err, tc)
		})
	}
}

// secretFileCase is one case of TestSecretFileRefusesHostileFiles. A
// refused case with no wantErr accepts any error.
type secretFileCase struct {
	name, path, want string
	wantErr          error
	refused          bool
}

// checkSecretFileCase checks one case of TestSecretFileRefusesHostileFiles.
func checkSecretFileCase(t *testing.T, got string, err error, tc secretFileCase) {
	t.Helper()

	if !tc.refused {
		if err != nil || got != tc.want {
			t.Fatalf("read %d bytes, %v; want %d bytes", len(got), err, len(tc.want))
		}

		return
	}

	if err == nil || got != "" {
		t.Fatalf("read %d bytes, %v; want a refusal", len(got), err)
	}

	refusal, ok := errors.AsType[*cli.RefusalError](err)
	if !ok || refusal.Setting() != cli.ByEnv(ldapBindFileEnvVar) || strings.Contains(err.Error(), tc.path) {
		t.Fatalf("want a refusal of %s without the file path", ldapBindFileEnvVar)
	}

	if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
		t.Fatalf("read error = %v, want %v", err, tc.wantErr)
	}
}
