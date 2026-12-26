package dustpan_test

import (
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

const (
	firstAdminToken  = "agreement-token-one-0123456789-0123456789"
	secondAdminToken = "agreement-token-two-0123456789-0123456789"
	thirdAdminToken  = "agreement-token-three-0123456789-0123456789"
)

// signerOf returns the signer of the seed that knows the public keys of the
// seeds in accepts.
func signerOf(t *testing.T, seed byte, accepts ...byte) *audit.Signer {
	t.Helper()

	signer := newTestSigner(t, seed)

	for _, other := range accepts {
		if err := signer.AddVerifyKey(newTestSigner(t, other).PublicKey()); err != nil {
			t.Fatalf("add verify key: %v", err)
		}
	}

	return signer
}

func signingOptions(st *sqlite.Store, signer *audit.Signer) []dustpan.Option {
	return []dustpan.Option{
		dustpan.WithAgreementStore(st), dustpan.WithAuditChain(audit.ChainOn), dustpan.WithAuditCheckpoints(signer),
	}
}

func tokenOptions(t *testing.T, st *sqlite.Store, tokens ...string) []dustpan.Option {
	t.Helper()

	authn, err := identity.NewStaticTokens(tokens...)
	if err != nil {
		t.Fatalf("authenticator: %v", err)
	}

	return []dustpan.Option{dustpan.WithAgreementStore(st), dustpan.WithAuthenticator(authn)}
}

// startAgreement runs the start steps of a new server and returns their error
// with the server.
func startAgreement(
	t *testing.T, st *sqlite.Store, blobs blob.Store, opts ...dustpan.Option,
) (*dustpan.Server, error) {
	t.Helper()

	srv, _ := newCheckpointServer(t, st, blobs, opts...)

	err := srv.Start(t.Context())

	return srv, err
}

// requireRefusedStart fails the test when err is not a refusal that holds each
// text of want, when the server answers a request, or when the audit log has no
// denied entry of a start. It returns the text of the error.
func requireRefusedStart(
	t *testing.T, st *sqlite.Store, srv *dustpan.Server, err error, want ...string,
) string {
	t.Helper()

	if err == nil {
		t.Fatal("the start passed, want a refusal")
	}

	if srv == nil {
		t.Fatal("the helper returned no server")
	}

	for _, text := range want {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("error %q does not hold %q", err, text)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/health/ready", http.NoBody)
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a server with a refused start answers %d, want 503", rec.Code)
	}

	entries := requireDeniedStart(t, st)

	for _, secret := range []string{firstAdminToken, secondAdminToken, thirdAdminToken, "argon2id"} {
		if strings.Contains(err.Error(), secret) || strings.Contains(fmt.Sprintf("%+v", entries), secret) {
			t.Error("the refusal holds a token or a verifier")
		}
	}

	return err.Error()
}

// requireDeniedStart fails the test when the newest entry of the installation is
// no refused start. It returns the entries.
func requireDeniedStart(t *testing.T, st *sqlite.Store) []audit.Entry {
	t.Helper()

	listing, listErr := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if listErr != nil {
		t.Fatalf("list the entries of the installation: %v", listErr)
	}

	if len(listing.Entries) == 0 {
		t.Fatal("the audit log is empty")
	}

	entry := listing.Entries[0]
	if entry.Outcome != audit.OutcomeDenied || entry.Channel != audit.ChannelStartup || entry.Reason == "" {
		t.Errorf("newest entry = %+v, want the refused start", entry)
	}

	return listing.Entries
}

// TestSigningKeyChangesInstanceByInstance changes the signing key of two
// instances in the documented order. A checkpoint of a scope is written only
// while the scope has no stored mismatch, so each new copy proves that no
// earlier step marked the scope.
func TestSigningKeyChangesInstanceByInstance(t *testing.T) {
	t.Parallel()

	st := openChainStore(t)
	blobs := openCheckpointBlobs(t)
	acme := createChainNamespace(t, st)

	run := func(signer *audit.Signer) chainServer {
		return runCheckpointServer(t, st, blobs, signingOptions(st, signer)...)
	}
	signed := func(step string, srv ...chainServer) {
		requireSignedEntry(t, st, blobs, acme, step)

		for _, s := range srv {
			waitForMetricLine(t, s.srv, "dustpan_audit_chain_invalid 0")
		}
	}
	entry := func(step string) { appendChainEntry(t, st, acme, step) }

	entry("both with the old key")

	a, b := run(signerOf(t, 1)), run(signerOf(t, 1))
	signed("both with the old key", a, b)

	a.stop()
	entry("first instance knows the new key")

	a = run(signerOf(t, 1, 2))
	signed("first instance knows the new key", a, b)

	b.stop()
	entry("second instance knows the new key")

	b = run(signerOf(t, 1, 2))
	signed("second instance knows the new key", a, b)

	a.stop()
	entry("first instance signs with the new key")

	a = run(signerOf(t, 2, 1))
	signed("first instance signs with the new key", a, b)

	// The second instance starts again while it still has the old key.
	b.stop()
	entry("restart with the old key")

	b = run(signerOf(t, 1, 2))
	signed("restart with the old key", a, b)

	b.stop()
	entry("second instance signs with the new key")

	b = run(signerOf(t, 2, 1))
	signed("second instance signs with the new key", a, b)

	requireRecordedSeeds(t, st, 1, 2)
}

// requireSignedEntry waits until the newest entry of ns has a checkpoint.
func requireSignedEntry(t *testing.T, st *sqlite.Store, blobs blob.Store, ns namespace.Namespace, step string) {
	t.Helper()

	listing, err := st.List(t.Context(), ns.Name, audit.Page{Size: 1, Before: 0})
	if err != nil || len(listing.Entries) != 1 {
		t.Fatalf("%s: list the newest entry: %v", step, err)
	}

	key, err := audit.CheckpointKey(0, ns.Name, listing.Entries[0].Sequence, strings.Repeat("0", 32))
	if err != nil {
		t.Fatalf("%s: checkpoint key: %v", step, err)
	}

	waitForCopy(t, blobs, key)
}

func requireRecordedSeeds(t *testing.T, st *sqlite.Store, seeds ...byte) {
	t.Helper()

	rows, err := st.ListSigningKeys(t.Context())
	if err != nil {
		t.Fatalf("list signing keys: %v", err)
	}

	got := make([]string, 0, len(rows))
	for _, row := range rows {
		got = append(got, row.ID)
	}

	want := make([]string, 0, len(seeds))
	for _, seed := range seeds {
		want = append(want, newTestSigner(t, seed).KeyID())
	}

	slices.Sort(got)
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Errorf("recorded signing keys = %v, want %v", got, want)
	}
}

// TestStartRefusesUnknownSigningKey starts a server in the wrong order: its new
// signing key comes before the recorded key is a verify key. The start is
// refused, no scope counts as invalid, and the text of the error is enough to
// repair it.
func TestStartRefusesUnknownSigningKey(t *testing.T) {
	t.Parallel()

	st := openChainStore(t)
	blobs := openCheckpointBlobs(t)
	acme := createChainNamespace(t, st)
	appendChainEntry(t, st, acme, "signed with the old key")

	first := runCheckpointServer(t, st, blobs, signingOptions(st, signerOf(t, 1))...)
	requireSignedEntry(t, st, blobs, acme, "old key")
	first.stop()

	srv, err := startAgreement(t, st, blobs, signingOptions(st, signerOf(t, 2))...)
	recorded := base64.StdEncoding.EncodeToString(signerOf(t, 1).PublicKey())
	text := requireRefusedStart(t, st, srv, err, "--audit-verify-keys-file", "DUSTPAN_AUDIT_VERIFY_KEYS_FILE", recorded,
		"(recorded by ", "\"audit checkpoints are on\" in the start log of the named instance")
	requireRecordedSeeds(t, st, 1)

	fields := strings.Fields(text)

	line, parseErr := audit.ParseVerifyKey(fields[len(fields)-1])
	if parseErr != nil {
		t.Fatalf("the last word of the error is no line of the verify keys file: %v", parseErr)
	}

	repaired := signerOf(t, 2)
	if addErr := repaired.AddVerifyKey(line); addErr != nil {
		t.Fatalf("add the key of the error: %v", addErr)
	}

	appendChainEntry(t, st, acme, "signed with the new key")

	second := runCheckpointServer(t, st, blobs, signingOptions(st, repaired)...)
	requireSignedEntry(t, st, blobs, acme, "new key")
	waitForMetricLine(t, second.srv, "dustpan_audit_chain_invalid 0")
	second.stop()

	// An instance that kept the old key and never got the new one is refused.
	srv, err = startAgreement(t, st, blobs, signingOptions(st, signerOf(t, 1))...)
	requireRefusedStart(t, st, srv, err, base64.StdEncoding.EncodeToString(signerOf(t, 2).PublicKey()))
}

// TestStartWithoutCheckpointsRecordsNoKey proves that a server with signed
// checkpoints off neither records nor compares a key.
func TestStartWithoutCheckpointsRecordsNoKey(t *testing.T) {
	t.Parallel()

	st := openChainStore(t)
	if _, err := startAgreement(t, st, openCheckpointBlobs(t), dustpan.WithAgreementStore(st)); err != nil {
		t.Fatalf("start: %v", err)
	}

	requireRecordedSeeds(t, st)

	rows, err := st.ListBootstrapTokens(t.Context())
	if err != nil || len(rows) != 0 {
		t.Errorf("recorded tokens = %+v, %v, want none for an authenticator with no list", rows, err)
	}
}

// TestStartRecordsTokens proves the first start with no record, a start with
// the same list, and a token that is replaced on one instance while the other
// one still has the old token.
func TestStartRecordsTokens(t *testing.T) {
	t.Parallel()

	st := openChainStore(t)
	blobs := openCheckpointBlobs(t)

	for _, tokens := range [][]string{
		{firstAdminToken, secondAdminToken},
		{firstAdminToken, secondAdminToken},
		{firstAdminToken, thirdAdminToken},
		{firstAdminToken, secondAdminToken},
	} {
		if _, err := startAgreement(t, st, blobs, tokenOptions(t, st, tokens...)...); err != nil {
			t.Fatalf("start: %v", err)
		}
	}

	rows, err := st.ListBootstrapTokens(t.Context())
	if err != nil {
		t.Fatalf("list tokens: %v", err)
	}

	positions := make([]int, 0, len(rows))
	for _, row := range rows {
		positions = append(positions, row.Position)
	}

	if !slices.Equal(positions, []int{1, 2, 2}) {
		t.Errorf("recorded positions = %v, want [1 2 2]", positions)
	}
}

// TestStartRefusesMovedToken proves the refusal of another order and of a list
// that lost its first token, and the repair through a deleted record.
func TestStartRefusesMovedToken(t *testing.T) {
	t.Parallel()

	st := openChainStore(t)
	blobs := openCheckpointBlobs(t)

	if _, err := startAgreement(t, st, blobs, tokenOptions(t, st, firstAdminToken, secondAdminToken)...); err != nil {
		t.Fatalf("first start: %v", err)
	}

	for _, tokens := range [][]string{{secondAdminToken, firstAdminToken}, {secondAdminToken}} {
		srv, err := startAgreement(t, st, blobs, tokenOptions(t, st, tokens...)...)
		requireRefusedStart(t, st, srv, err, "DUSTPAN_ADMIN_TOKEN", "DUSTPAN_ADMIN_TOKEN_FILE",
			"the token at position 1 is recorded for position 2", "/api/dustpan/v1/bootstrap-tokens/bat-")

		if !errors.Is(err, installation.ErrTokenMoved) {
			t.Errorf("error = %v, want ErrTokenMoved", err)
		}
	}

	rows, err := st.ListBootstrapTokens(t.Context())
	if err != nil || len(rows) != 2 {
		t.Fatalf("recorded tokens = %+v, %v, want 2", rows, err)
	}

	for _, row := range rows {
		entry := storetest.ServerChange(row.RecordedAt, "bootstrap-tokens/"+row.ID)
		if err := st.DeleteBootstrapToken(t.Context(), row.ID, entry); err != nil {
			t.Fatalf("delete the record: %v", err)
		}
	}

	if _, err := startAgreement(t, st, blobs, tokenOptions(t, st, secondAdminToken, firstAdminToken)...); err != nil {
		t.Errorf("start with the new order after the delete: %v", err)
	}
}

// TestRefusedStartLeavesNoSigningKey starts with a new signing key and a moved
// token. The refused start must not leave its key in the record, because each
// other instance would then refuse to start.
func TestRefusedStartLeavesNoSigningKey(t *testing.T) {
	t.Parallel()

	st := openChainStore(t)
	blobs := openCheckpointBlobs(t)

	unchanged := slices.Concat(
		signingOptions(st, signerOf(t, 1)),
		tokenOptions(t, st, firstAdminToken, secondAdminToken),
	)
	if _, err := startAgreement(t, st, blobs, unchanged...); err != nil {
		t.Fatalf("first start: %v", err)
	}

	srv, err := startAgreement(t, st, blobs, slices.Concat(
		signingOptions(st, signerOf(t, 2, 1)), tokenOptions(t, st, secondAdminToken, firstAdminToken),
	)...)
	requireRefusedStart(t, st, srv, err, "DUSTPAN_ADMIN_TOKEN")
	requireRecordedSeeds(t, st, 1)

	if _, err := startAgreement(t, st, blobs, unchanged...); err != nil {
		t.Errorf("restart of the unchanged instance: %v", err)
	}
}

// TestStartRefusedByAnotherStepLeavesNoRecord starts with no way to sign in, so
// another step of the start refuses. The record must stay empty.
func TestStartRefusedByAnotherStepLeavesNoRecord(t *testing.T) {
	t.Parallel()

	st := openChainStore(t)

	srv, err := startAgreement(t, st, openCheckpointBlobs(t), slices.Concat(
		signingOptions(st, signerOf(t, 1)), tokenOptions(t, st, firstAdminToken), lockoutOptions(t, st),
	)...)
	if err == nil || srv == nil {
		t.Fatal("the start passed, want the refusal of the sign-in path")
	}

	if errors.Is(err, installation.ErrInvalidAgreement) || strings.Contains(err.Error(), "DUSTPAN_ADMIN_TOKEN") {
		t.Errorf("error = %v, want the refusal of another step", err)
	}

	requireRecordedSeeds(t, st)

	rows, err := st.ListBootstrapTokens(t.Context())
	if err != nil || len(rows) != 0 {
		t.Errorf("recorded tokens = %+v, %v, want none", rows, err)
	}
}

// staticPasswordOff is a static layer that turns the password sign-in off.
type staticPasswordOff struct{}

func (staticPasswordOff) Lookup(key string) (setting.StaticValue, bool) {
	return setting.StaticValue{
		Source: setting.SourceFlag,
		Value:  "false",
		By:     "--test",
	}, key == localuser.SettingEnabled
}

// lockoutOptions gives a configuration with which nobody can sign in, so the
// check of the sign-in path refuses the start.
func lockoutOptions(t *testing.T, st *sqlite.Store) []dustpan.Option {
	t.Helper()

	return []dustpan.Option{
		dustpan.WithSettings(st.SettingStore(), access.SettingDeclarations(), staticPasswordOff{}),
	}
}

// openAgreementDatabase opens a store and a second connection to its database.
func openAgreementDatabase(t *testing.T) (*sqlite.Store, *sql.DB) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")

	st, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	raw, err := sql.Open("sqlite3", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := raw.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	})

	return st, raw
}

// openAgreementFile opens a store and a function with which a test changes the
// record like a person with write access.
func openAgreementFile(t *testing.T) (*sqlite.Store, func(statement string)) {
	t.Helper()

	st, raw := openAgreementDatabase(t)

	return st, func(statement string) {
		t.Helper()

		if _, err := raw.ExecContext(t.Context(), statement); err != nil {
			t.Fatalf("change the record: %v", err)
		}
	}
}

// TestStartRefusesLostSalt removes the salt of the recorded tokens, and then
// replaces it. Without the check, a start with another order would pass.
func TestStartRefusesLostSalt(t *testing.T) {
	t.Parallel()

	st, change := openAgreementFile(t)
	blobs := openCheckpointBlobs(t)
	if _, err := startAgreement(t, st, blobs, tokenOptions(t, st, firstAdminToken, secondAdminToken)...); err != nil {
		t.Fatalf("first start: %v", err)
	}

	for _, damage := range []string{
		"DELETE FROM bootstrap_token_hashing",
		"INSERT INTO bootstrap_token_hashing (id, salt, memory_kib, iterations, parallelism) " +
			"VALUES (1, zeroblob(16), 19456, 2, 1)",
	} {
		change(damage)

		for _, tokens := range [][]string{{secondAdminToken, firstAdminToken}, {firstAdminToken, secondAdminToken}} {
			srv, err := startAgreement(t, st, blobs, tokenOptions(t, st, tokens...)...)
			requireRefusedStart(t, st, srv, err, "DUSTPAN_ADMIN_TOKEN", "bootstrap_tokens", "bootstrap_token_hashing",
				"delete all rows of both tables", "Repair the record")
		}
	}
}

// TestStartRefusesDamagedRow changes one row of each part of the record. The
// refusal names the table and the row, and it has a denied entry.
func TestStartRefusesDamagedRow(t *testing.T) {
	t.Parallel()

	st, change := openAgreementFile(t)
	blobs := openCheckpointBlobs(t)
	options := slices.Concat(signingOptions(st, signerOf(t, 1)), tokenOptions(t, st, firstAdminToken))

	if _, err := startAgreement(t, st, blobs, options...); err != nil {
		t.Fatalf("first start: %v", err)
	}

	keys, keyErr := st.ListSigningKeys(t.Context())
	tokens, tokenErr := st.ListBootstrapTokens(t.Context())

	if keyErr != nil || tokenErr != nil || len(keys) != 1 || len(tokens) != 1 {
		t.Fatalf("record = %+v, %+v (%v, %v), want one row of each", keys, tokens, keyErr, tokenErr)
	}

	change("UPDATE bootstrap_tokens SET recorded_by = 'a b'")

	srv, err := startAgreement(t, st, blobs, options...)
	requireRefusedStart(t, st, srv, err, "the row "+tokens[0].ID+" of the table bootstrap_tokens is damaged",
		"Repair the record")

	change("UPDATE audit_signing_keys SET recorded_by = 'a b'")

	srv, err = startAgreement(t, st, blobs, options...)
	requireRefusedStart(t, st, srv, err, "the row "+keys[0].ID+" of the table audit_signing_keys is damaged",
		"Repair the record")
}
