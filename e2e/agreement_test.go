//go:build e2e

package e2e_test

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// signingKeysList is the path of the list of the recorded signing keys.
const signingKeysList = "/api/dustpan/v1/audit-signing-keys"

// agreementRecord is the part of both lists of the record that the step reads.
type agreementRecord struct {
	SigningKeys     []agreementRow `json:"signingKeys"`
	BootstrapTokens []agreementRow `json:"bootstrapTokens"`
}

// agreementRow is one row of a list: a signing key has a public key, and a
// token has a subject.
type agreementRow struct {
	ID        string `json:"id"`
	PublicKey string `json:"publicKey"`
	Subject   string `json:"subject"`
}

// TestBinaryAgreement proves the user path of the record that each start
// compares itself with. The real binary refuses another audit signing key and
// another order of the admin tokens, and it starts after a repair that uses
// only the text of the error.
func TestBinaryAgreement(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("the step restarts the real server binary, so it needs E2E_SERVER=binary")
	}

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			env := e2e.NewEnv(t.Context(), t, e2e.NoCLI(), db)
			if env.HAEnabled() {
				t.Skip("needs one server: the refusal proves the start of one process")
			}

			env.StopServer(t.Context(), t)
			runTokenAgreement(t, env)
			runSigningKeyAgreement(t, env)
		})
	}
}

// runTokenAgreement starts the server with its two admin tokens in the other
// order, and then with the recorded order.
func runTokenAgreement(t *testing.T, env *e2e.Env) {
	t.Helper()

	first, second := env.AdminToken(), env.TokenB()

	env.SetServerEnv("DUSTPAN_ADMIN_TOKEN=" + second + "," + first)

	out := requireRefusal(t, env, "DUSTPAN_ADMIN_TOKEN", "position 1", "position 2")
	if strings.Contains(out, first) || strings.Contains(out, second) {
		t.Fatal("the refusal holds an admin token")
	}

	env.SetServerEnv()
	env.StartServer(t.Context(), t)

	rows := agreementList(t, env, "/api/dustpan/v1/bootstrap-tokens").BootstrapTokens
	if len(rows) != 2 || rows[0].Subject != "admin" || rows[1].Subject != "admin-2" {
		t.Fatalf("recorded tokens = %+v, want one for admin and one for admin-2", rows)
	}

	env.StopServer(t.Context(), t)
}

// runSigningKeyAgreement records a signing key, starts with another key, and
// repairs the start with the line that the error gives.
func runSigningKeyAgreement(t *testing.T, env *e2e.Env) {
	t.Helper()

	dir := t.TempDir()
	verifyFile := filepath.Join(dir, "verify.keys")

	env.SetServerEnv(signingEnv(newSeedFile(t, dir, "first.key"), "")...)
	env.StartServer(t.Context(), t)

	rows := agreementList(t, env, "/api/dustpan/v1/audit-signing-keys").SigningKeys
	if len(rows) != 1 {
		t.Fatalf("recorded signing keys = %+v, want one", rows)
	}

	env.StopServer(t.Context(), t)

	second := newSeedFile(t, dir, "second.key")
	env.SetServerEnv(signingEnv(second, "")...)

	out := requireRefusal(t, env, "DUSTPAN_AUDIT_VERIFY_KEYS_FILE", rows[0].ID)

	// The line comes from the text of the error only, as an operator copies it.
	line := lastWordOfError(t, out)
	if line != rows[0].PublicKey {
		t.Fatalf("the error ends with %q, want the recorded public key %q", line, rows[0].PublicKey)
	}

	if err := os.WriteFile(verifyFile, []byte(line+"\n"), 0o600); err != nil {
		t.Fatalf("write the verify keys file: %v", err)
	}

	env.SetServerEnv(signingEnv(second, verifyFile)...)
	env.StartServer(t.Context(), t)

	if got := agreementList(t, env, "/api/dustpan/v1/audit-signing-keys").SigningKeys; len(got) != 2 {
		t.Fatalf("recorded signing keys after the change = %+v, want two", got)
	}

	forgetSigningKeys(t, env, dir, rows[0].ID)
}

// forgetSigningKeys follows the steps "Forget a signing key" of the guide "Run
// several instances" for both recorded keys. first is the ID of the key that the
// running server does not sign with. At the end, the server signs with a third
// key that knows none of them.
func forgetSigningKeys(t *testing.T, env *e2e.Env, dir, first string) {
	t.Helper()

	recorded := agreementList(t, env, signingKeysList).SigningKeys

	for _, row := range recorded {
		if row.ID != first {
			requireKeyDelete(t, env, row.ID, http.StatusConflict,
				"--audit-checkpoints=false", "--audit-signing-key-file", "--audit-verify-keys-file")
		}
	}

	env.StopServer(t.Context(), t)

	// The setting alone is not enough: the refusal names the file that must go.
	third := newSeedFile(t, dir, "third.key")
	env.SetServerEnv(
		"DUSTPAN_AUDIT_CHAIN=on", "DUSTPAN_AUDIT_CHECKPOINTS=false", "DUSTPAN_AUDIT_SIGNING_KEY_FILE="+third,
	)
	requireRefusal(t, env, "--audit-signing-key-file")

	env.SetServerEnv("DUSTPAN_AUDIT_CHAIN=on", "DUSTPAN_AUDIT_CHECKPOINTS=false")
	env.StartServer(t.Context(), t)

	for _, row := range recorded {
		requireKeyDelete(t, env, row.ID, http.StatusNoContent)
	}

	env.StopServer(t.Context(), t)
	env.SetServerEnv(signingEnv(third, "")...)
	env.StartServer(t.Context(), t)

	got := agreementList(t, env, signingKeysList).SigningKeys
	if len(got) != 1 || slices.Contains(recorded, got[0]) {
		t.Fatalf("recorded signing keys after both keys are forgotten = %+v, want the third key only", got)
	}

	// The checkpoints of the deleted keys do not pass the check, so the last step
	// starts a new epoch.
	status, body, err := env.ServerAPIStatus(t.Context(), http.MethodPost, "/api/server/audit/checkpoint-epochs", "")
	if err != nil || status != http.StatusCreated {
		t.Fatalf("start a new checkpoint epoch = %d, %v, want 201:\n%s", status, err, body)
	}
}

// requireKeyDelete deletes the recorded signing key id and fails the test when
// the answer has another status or does not hold each part.
func requireKeyDelete(t *testing.T, env *e2e.Env, id string, want int, parts ...string) {
	t.Helper()

	status, body, err := env.ServerAPIStatus(t.Context(), http.MethodDelete, signingKeysList+"/"+id, "")
	if err != nil || status != want {
		t.Fatalf("DELETE the signing key %s = %d, %v, want %d:\n%s", id, status, err, want, body)
	}

	for _, part := range parts {
		if !strings.Contains(body, part) {
			t.Fatalf("the answer does not name %q:\n%s", part, body)
		}
	}
}

// signingEnv returns the variables of a server that signs its audit
// checkpoints with the key in keyFile and accepts the keys in verifyFile.
func signingEnv(keyFile, verifyFile string) []string {
	pairs := []string{
		"DUSTPAN_AUDIT_CHAIN=on", "DUSTPAN_AUDIT_CHECKPOINTS=true", "DUSTPAN_AUDIT_SIGNING_KEY_FILE=" + keyFile,
	}
	if verifyFile != "" {
		pairs = append(pairs, "DUSTPAN_AUDIT_VERIFY_KEYS_FILE="+verifyFile)
	}

	return pairs
}

// newSeedFile writes a new random signing key to a file of dir.
func newSeedFile(t *testing.T, dir, name string) string {
	t.Helper()

	seed := make([]byte, 32)
	// crypto/rand.Read never returns an error.
	_, _ = rand.Read(seed)

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(seed)+"\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}

	return path
}

// requireRefusal fails unless the start is refused with an error that holds
// each part, and returns the output.
func requireRefusal(t *testing.T, env *e2e.Env, parts ...string) string {
	t.Helper()

	code, out := env.StartServerExpectingRefusal(t.Context(), t, env.DatabaseURL(t))
	if code == 0 {
		t.Fatalf("serve exits with status 0, want a refusal\n%s", out)
	}

	for _, part := range parts {
		if !strings.Contains(out, part) {
			t.Fatalf("the refusal does not name %q:\n%s", part, out)
		}
	}

	return out
}

// lastWordOfError returns the last word of the output of a refused start.
func lastWordOfError(t *testing.T, out string) string {
	t.Helper()

	words := strings.Fields(out)
	if len(words) == 0 {
		t.Fatal("the refused start printed nothing")
	}

	return words[len(words)-1]
}

// agreementList returns the body of one list of the record.
func agreementList(t *testing.T, env *e2e.Env, path string) agreementRecord {
	t.Helper()

	status, body, err := env.ServerAPIStatus(t.Context(), http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET %s = %d, %v, want 200:\n%s", path, status, err, body)
	}

	var record agreementRecord
	if err := json.Unmarshal([]byte(body), &record); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}

	return record
}
