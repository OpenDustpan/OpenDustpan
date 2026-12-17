package cli_test

import (
	"bytes"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
)

func TestRegistryCommandRequests(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", "")
	setTokenEnv(t, "variable")
	const path = "/api/dustpan/v1/namespaces/acme/registry"
	const version = path + "/releases/provider/payments/1.0.0"
	srv := serveCollectionCommands(t, []commandAnswer{
		{
			method: http.MethodGet,
			path:   path + "/releases",
			body:   "",
			status: http.StatusOK,
			answer: `{"releases":[{"kind":"provider","name":"payments","version":"1.0.0","state":"deprecated","system":""}]}`,
		},
		{method: http.MethodGet, path: path + "/keys", body: "", status: http.StatusOK, answer: `{"keys":[]}`},
		{method: http.MethodGet, path: version, body: "", status: http.StatusOK, answer: `{"state":"published"}`},
		{
			method: http.MethodPost,
			path:   version + "/revoke",
			body:   `{"reason":"bad"}`,
			status: http.StatusNoContent,
			answer: "",
		},
	})
	for _, tt := range []struct {
		path, id, want string
		args           []string
	}{
		{"release list", "listRegistryReleases", "KIND\tNAME\tSYSTEM\tVERSION\tSTATE\nprovider\tpayments\t\t1.0.0\tdeprecated\n", nil},
		{"keys list", "listRegistryKeys", "{\"keys\":[]}\n", nil},
		{"release show", "showRegistryRelease", "{\"state\":\"published\"}\n", []string{"--kind", "provider", "--name", "payments", "--version", "1.0.0"}},
		{"release revoke", "revokeRegistryRelease", "Revoked provider payments 1.0.0.\n", []string{"--kind", "provider", "--name", "payments", "--version", "1.0.0", "--reason", "bad"}},
	} {
		var stdout, stderr bytes.Buffer
		args := append([]string{"--server", srv.URL, "--namespace", "acme"}, tt.args...)
		err := cli.RegistryCommand(tt.path, tt.id, "").
			Run(t.Context(), args, &stdout, &stderr)
		if err != nil ||
			stdout.String() != tt.want {
			t.Fatalf("%s: %q, %v", tt.path, stdout.String(), err)
		}
	}
}
