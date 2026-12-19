//go:build e2e

package e2e_test

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestServeDatabaseTransport proves through the real binary the transport
// rule of a PostgreSQL database URL: serve and doctor refuse a mode below
// verify-full without --allow-insecure-database, refuse a fallback mode also
// with it, and serve logs one warning when the setting lets a weaker mode
// start. No database listens on the address, so an allowed start then fails
// at the connection.
func TestServeDatabaseTransport(t *testing.T) {
	t.Parallel()

	bin := e2e.BuildBinaryWithVersion(t.Context(), t, t.TempDir(), "")
	keyFile := filepath.Join(t.TempDir(), "serve.key")

	writeServeKey(t, bin, keyFile)

	const (
		refusedText  = "the database URL uses sslmode require for host 127.0.0.1:1, which does not verify the server"
		fallbackText = "the database URL uses sslmode prefer for host 127.0.0.1:1, which can fall back to plain text"
		warningText  = `"level":"WARN","msg":"the database connection has no verified TLS","mode":"disable",` +
			`"host":"127.0.0.1:1","setting":"allow-insecure-database"`
	)

	cases := []struct {
		name, url, command string
		env                []string
		want               string
	}{
		{"serve, require", "postgres://127.0.0.1:1/app?sslmode=require", "serve", nil, refusedText},
		{"doctor, require", "postgres://127.0.0.1:1/app?sslmode=require", "doctor", nil, refusedText},
		{
			"serve, prefer with the setting", "postgres://127.0.0.1:1/app?sslmode=prefer", "serve",
			[]string{"DUSTPAN_ALLOW_INSECURE_DATABASE=true"},
			fallbackText,
		},
		{
			"serve, disable with the setting", "postgres://127.0.0.1:1/app?sslmode=disable&connect_timeout=1", "serve",
			[]string{"DUSTPAN_ALLOW_INSECURE_DATABASE=true"},
			warningText,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env := append([]string{"DUSTPAN_DATABASE=" + tc.url}, tc.env...)

			out, err := runBinaryWithEnv(t, bin, env,
				tc.command, "--key-encryption-key-file", keyFile, "--listen", "127.0.0.1:0")

			exit, isExit := errors.AsType[*exec.ExitError](err)
			if !isExit || exit.ExitCode() == 0 {
				t.Fatalf("%s: err = %v, want a non-zero exit; output:\n%s", tc.command, err, out)
			}

			if !strings.Contains(out, tc.want) {
				t.Fatalf("%s output lacks %q:\n%s", tc.command, tc.want, out)
			}
		})
	}
}
