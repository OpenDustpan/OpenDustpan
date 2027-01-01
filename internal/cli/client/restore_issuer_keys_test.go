package client_test

import (
	"bytes"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli/client"
)

// TestRestorePrintsTheIssuerKeys proves that the command prints what the
// restore did with the signing keys, and the next step. The test sets the admin
// token, so it cannot run in parallel.
func TestRestorePrintsTheIssuerKeys(t *testing.T) {
	t.Setenv(client.AdminTokenEnvVar, "test-token")

	cases := []struct{ name, more, want, not string }{
		{name: "none", more: "", want: "", not: "signing key"},
		{
			name: "kept", not: "no signing key",
			want: "signing keys of the OIDC issuer: 2 of the backup ended, 1 from before the restore stay\n",
			more: `,"issuerKeys":{"endedKeys":2,"keptKeys":1,"newKeyNamespaces":0,"activeKeys":0}`,
		},
		{
			name: "new", not: "sign again",
			want: "namespaces with no signing key: 4\n" +
				"Each gets new keys. Each cloud that trusts one of them must read the new key set.\n",
			more: `,"issuerKeys":{"endedKeys":3,"keptKeys":0,"newKeyNamespaces":4,"activeKeys":0}`,
		},
		{
			name: "active", not: "no signing key",
			want: "signing keys that sign again from the backup: 5\n" +
				"Make an emergency rotation in each namespace where a key ended after the backup.\n",
			more: `,"issuerKeys":{"endedKeys":0,"keptKeys":0,"newKeyNamespaces":0,"activeKeys":5}`,
		},
	}

	for _, tc := range cases {
		srv := serveRestoreAnswer(t, "succeeded", tc.more)

		var stdout, stderr bytes.Buffer

		err := client.RestoreCommand(
			t.Context(),
			[]string{"--server", srv.URL, "--backup", "bkp-aaa"},
			&stdout,
			&stderr,
		)
		if err != nil {
			t.Fatalf("%s: restore = %v", tc.name, err)
		}

		if !strings.Contains(stdout.String(), tc.want) || strings.Contains(stdout.String(), tc.not) {
			t.Errorf("%s: output = %q, want %q and not %q", tc.name, stdout.String(), tc.want, tc.not)
		}
	}
}
