package client_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/cli/client"
)

// TestAdminTokenFileRefusalNamesItsSource proves that each reader of the token
// file gives the layer that supplied it in the refusal, and never the path.
func TestAdminTokenFileRefusalNamesItsSource(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "tokens")
	mode := os.FileMode(0o600)
	if err := os.WriteFile(path, []byte("x\n"), mode); err != nil {
		t.Fatalf("write token file: %v", err)
	}

	mode |= 0o044
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod token file: %v", err)
	}

	lookup := func(key string) (string, bool) {
		if key == client.AdminTokenFileEnvVar {
			return path, true
		}

		return "", false
	}

	tests := []struct {
		name   string
		source cli.Source
		want   string
		read   func(cli.Source) error
	}{
		{
			name: "flag", source: cli.SourceFlag, want: ", set by the flag",
			read: func(source cli.Source) error {
				_, err := client.ReadAdminTokenFile(path, source)

				return err
			},
		},
		{
			name: "variable", source: cli.SourceEnv, want: ", set by the variable",
			read: func(cli.Source) error {
				_, err := client.LoadAdminTokensFrom(t.Context(), lookup)

				return err
			},
		},
		{
			name: "file", source: cli.SourceFile, want: ", set by the key admin-token-file of the configuration file",
			read: func(source cli.Source) error {
				_, err := client.LoadAdminTokensFromSource(t.Context(), lookup, source)

				return err
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.read(tc.source)
			if !errors.Is(err, client.ErrAdminTokenFilePermissions) {
				t.Fatalf("read token file = %v, want ErrAdminTokenFilePermissions", err)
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
