package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
)

const (
	tokenA = "token-a-0123456789abcdef0123456789"
	tokenB = "token-b-0123456789abcdef0123456789"
)

// writeTokenFile writes content to a new file with mode and returns its path.
func writeTokenFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "admin-token")

	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write token file: %v", err)
	}

	// WriteFile applies the umask; set the mode the case names.
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod token file: %v", err)
	}

	return path
}

func TestLoadAdminTokensFrom(t *testing.T) {
	t.Parallel()

	private := writeTokenFile(t, tokenA+"\n\n"+tokenB+",\n", 0o600)
	shared := writeTokenFile(t, tokenA+"\n", 0o644)
	empty := writeTokenFile(t, "\n \n", 0o600)
	missing := filepath.Join(t.TempDir(), "no-such-file")

	tests := []struct {
		name    string
		env     map[string]string
		want    []string
		wantErr error
	}{
		{
			name:    "the variable holds comma-separated tokens",
			env:     map[string]string{adminTokenEnvVar: tokenA + "," + tokenB},
			want:    []string{tokenA, tokenB},
			wantErr: nil,
		},
		{
			name:    "the variable wins over the file",
			env:     map[string]string{adminTokenEnvVar: tokenB, adminTokenFileEnvVar: private},
			want:    []string{tokenB},
			wantErr: nil,
		},
		{
			name:    "the file holds tokens on lines and after commas, blank lines skipped",
			env:     map[string]string{adminTokenFileEnvVar: private},
			want:    []string{tokenA, tokenB},
			wantErr: nil,
		},
		{
			name:    "a blank variable falls back to the file",
			env:     map[string]string{adminTokenEnvVar: " ", adminTokenFileEnvVar: private},
			want:    []string{tokenA, tokenB},
			wantErr: nil,
		},
		{
			name:    "a file that group or other users can read is refused",
			env:     map[string]string{adminTokenFileEnvVar: shared},
			want:    nil,
			wantErr: errAdminTokenFilePermissions,
		},
		{
			name:    "a file with no token is refused",
			env:     map[string]string{adminTokenFileEnvVar: empty},
			want:    nil,
			wantErr: errAdminTokenMissing,
		},
		{
			name:    "a missing file is refused",
			env:     map[string]string{adminTokenFileEnvVar: missing},
			want:    nil,
			wantErr: os.ErrNotExist,
		},
		{
			name:    "no setting is refused",
			env:     map[string]string{},
			want:    nil,
			wantErr: errAdminTokenMissing,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			lookup := func(key string) (string, bool) {
				value, ok := tc.env[key]

				return value, ok
			}

			got, err := loadAdminTokensFrom(t.Context(), lookup)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("load admin tokens: err = %v, want %v", err, tc.wantErr)
			}

			if !slices.Equal(got, tc.want) {
				t.Fatalf("load admin tokens = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoadAdminTokensClearsVariable(t *testing.T) {
	t.Setenv(adminTokenEnvVar, tokenA)

	got, err := loadAdminTokens(t.Context(), os.LookupEnv)
	if err != nil {
		t.Fatalf("load admin tokens: %v", err)
	}

	if !slices.Equal(got, []string{tokenA}) {
		t.Fatalf("load admin tokens = %q, want %q", got, []string{tokenA})
	}

	if value, ok := os.LookupEnv(adminTokenEnvVar); ok {
		t.Fatalf("%s = %q after the read, want it cleared", adminTokenEnvVar, value)
	}
}

func TestLoadAdminTokensKeepsFileVariable(t *testing.T) {
	path := writeTokenFile(t, tokenA, 0o600)

	if err := os.Unsetenv(adminTokenEnvVar); err != nil {
		t.Fatalf("unset %s: %v", adminTokenEnvVar, err)
	}

	t.Setenv(adminTokenFileEnvVar, path)

	got, err := loadAdminTokens(t.Context(), os.LookupEnv)
	if err != nil {
		t.Fatalf("load admin tokens: %v", err)
	}

	if !slices.Equal(got, []string{tokenA}) {
		t.Fatalf("load admin tokens = %q, want %q", got, []string{tokenA})
	}

	if value, _ := os.LookupEnv(adminTokenFileEnvVar); value != path {
		t.Fatalf("%s = %q after the read, want the path kept: it names no secret", adminTokenFileEnvVar, value)
	}
}

func TestServeAdminTokenFile(t *testing.T) {
	setServeEnv(t, testKeyBase64())

	if err := os.Unsetenv(adminTokenEnvVar); err != nil {
		t.Fatalf("unset %s: %v", adminTokenEnvVar, err)
	}

	dbPath := filepath.Join(t.TempDir(), "dustpan.db")
	args := []string{"--database", "sqlite:" + dbPath, "--listen", "127.0.0.1:0"}

	t.Setenv(adminTokenFileEnvVar, writeTokenFile(t, adminTestToken+"\n", 0o600))

	if err := startServer(t, args...); err != nil {
		t.Fatalf("serve with a token file: %v", err)
	}

	// A start clears the key variable after it reads it.
	t.Setenv(keyEnvVar, testKeyBase64())
	t.Setenv(adminTokenFileEnvVar, writeTokenFile(t, adminTestToken+"\n", 0o640))

	if err := serve(t.Context(), args, new(lockedBuffer)); !errors.Is(err, errAdminTokenFilePermissions) {
		t.Fatalf("serve with a group-readable token file: err = %v, want %v", err, errAdminTokenFilePermissions)
	}

	t.Setenv(keyEnvVar, testKeyBase64())
	t.Setenv(adminTokenFileEnvVar, "")

	if err := serve(t.Context(), args, new(lockedBuffer)); !errors.Is(err, errAdminTokenMissing) {
		t.Fatalf("serve with no token: err = %v, want %v", err, errAdminTokenMissing)
	}
}

func TestBackupTokenFromFile(t *testing.T) {
	t.Setenv(adminTokenEnvVar, "")
	t.Setenv(adminTokenFileEnvVar, writeTokenFile(t, tokenB+"\n"+tokenA+"\n", 0o600))

	got, err := backupToken(t.Context())
	if err != nil {
		t.Fatalf("backup token: %v", err)
	}

	if got != tokenB {
		t.Fatalf("backup token = %q, want the first token %q", got, tokenB)
	}

	t.Setenv(adminTokenFileEnvVar, "")

	if _, err := backupToken(t.Context()); !errors.Is(err, errBackupNoToken) {
		t.Fatalf("backup token with no setting: err = %v, want %v", err, errBackupNoToken)
	}
}

func TestAdminTokenFileRefusalNamesItsSource(t *testing.T) {
	t.Parallel()

	path := writeTokenFile(t, "x\n", 0o644)
	lookup := func(key string) (string, bool) {
		if key == adminTokenFileEnvVar {
			return path, true
		}

		return "", false
	}

	for _, tc := range []struct {
		name   string
		source cli.Source
		want   string
	}{
		{name: "flag", source: cli.SourceFlag, want: ", set by the flag"},
		{name: "variable", source: cli.SourceEnv, want: ", set by the variable"},
		{
			name: "file", source: cli.SourceFile,
			want: ", set by the key admin-token-file of the configuration file",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := adminAuthenticatorSource(t.Context(), lookup, tc.source)
			if !errors.Is(err, errAdminTokenFilePermissions) {
				t.Fatalf("authenticator = %v, want errAdminTokenFilePermissions", err)
			}

			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("refusal %q does not contain %q", err, tc.want)
			}

			if strings.Contains(err.Error(), path) {
				t.Errorf("refusal %q shows the token file path", err)
			}
		})
	}
}
