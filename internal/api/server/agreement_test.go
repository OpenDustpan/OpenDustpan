package server_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

const (
	signingKeysRoute  = "/api/dustpan/v1/audit-signing-keys"
	adminRecordsRoute = "/api/dustpan/v1/bootstrap-tokens"
	// agreementVerifier is the start of the hash of each recorded token. One
	// more character completes the base64 text of 32 bytes.
	agreementVerifier = "storedVerifier0123456789012345678901234567"
)

// agreementIDs are the IDs of a recorded key and a recorded token.
type agreementIDs struct {
	key   string
	token string
}

// seedAgreement records one signing key and two tokens, and returns the ID of
// the key and of the second token.
func seedAgreement(t *testing.T, st *sqlite.Store) agreementIDs {
	t.Helper()

	at := time.Date(2026, time.October, 20, 8, 0, 0, 0, time.UTC)
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize))

	use := installation.SigningKeyUse{
		PublicKey: base64.StdEncoding.EncodeToString(key[ed25519.SeedSize:]), Instance: "i-1", Accepts: nil,
	}
	hashing := installation.TokenHashing{
		Salt: make([]byte, installation.MinTokenSaltBytes), MemoryKiB: 19456, Iterations: 2, Parallelism: 1,
	}
	prefix := hashing.VerifierPrefix() + agreementVerifier
	tokens := installation.TokenUse{
		Instance: "i-1", Verifiers: []string{prefix + "A", prefix + "Q"}, Hashing: hashing,
	}
	entry := storetest.ServerChange(at, "seed")

	plan, err := st.RecordStart(t.Context(), installation.StartUse{At: at, SigningKey: &use, Tokens: &tokens},
		&installation.StartEntries{SigningKey: entry, Tokens: entry})
	if err != nil {
		t.Fatalf("record a start: %v", err)
	}

	return agreementIDs{key: plan.SigningKey.ID, token: plan.Tokens.Add[1].ID}
}

// newAgreementHandler returns a handler of the record in st, for a server that
// signs with the key signingKeyID and with the setting freshAuthEnabled off.
func newAgreementHandler(
	t *testing.T, st *sqlite.Store, signingKeyID string, deny ...identity.Action,
) testHandler {
	t.Helper()

	handler := newInstallationHandler(t, st, nil, &apiserver.Agreement{Store: st, SigningKeyID: signingKeyID}, deny...)
	handler.SetFreshPolicy(freshstep.PolicyFunc(func(context.Context) bool { return false }))

	return handler
}

// requireAgreementRows fails the test when the record does not hold the counts.
func requireAgreementRows(t *testing.T, st *sqlite.Store, keys, tokens int) {
	t.Helper()

	gotKeys, keyErr := st.ListSigningKeys(t.Context())
	gotTokens, tokenErr := st.ListBootstrapTokens(t.Context())

	if keyErr != nil || tokenErr != nil || len(gotKeys) != keys || len(gotTokens) != tokens {
		t.Fatalf("record = %d keys and %d tokens (%v, %v), want %d and %d",
			len(gotKeys), len(gotTokens), keyErr, tokenErr, keys, tokens)
	}
}

func TestAgreementLists(t *testing.T) {
	t.Parallel()

	st := openEpochStore(t)
	ids := seedAgreement(t, st)
	handler := newAgreementHandler(t, st, "")

	for path, want := range map[string][]string{
		signingKeysRoute: {
			`"id":"` + ids.key + `"`, `"publicKey":"`, `"recordedAt":"2026-10-20T08:00:00Z"`, `"recordedBy":"i-1"`,
		},
		adminRecordsRoute: {`"subject":"admin"`, `"subject":"admin-2"`, `"id":"` + ids.token + `"`},
	} {
		status, body := serveMaintenance(t, handler, http.MethodGet, path, "")
		if status != http.StatusOK {
			t.Errorf("GET %s: status %d, body %s, want 200", path, status, body)
		}

		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Errorf("GET %s: body %s does not hold %s", path, body, text)
			}
		}

		if strings.Contains(body, agreementVerifier) {
			t.Errorf("GET %s: the answer holds a verifier", path)
		}
	}
}

func TestAgreementDelete(t *testing.T) {
	t.Parallel()

	st := openEpochStore(t)
	ids := seedAgreement(t, st)
	handler := newAgreementHandler(t, st, "")

	for _, tc := range []struct{ route, id, action string }{
		{route: signingKeysRoute, id: ids.key, action: string(identity.ActionServerManageAudit)},
		{route: adminRecordsRoute, id: ids.token, action: string(identity.ActionServerManageSettings)},
	} {
		path := tc.route + "/" + tc.id

		if status, body := serveMaintenance(t, handler, http.MethodDelete, path, ""); status != http.StatusNoContent {
			t.Fatalf("DELETE %s: status %d, body %s, want 204", path, status, body)
		}

		entry := serverEntries(t, st)[0]
		if entry.Action != tc.action || entry.Outcome != audit.OutcomeSuccess || entry.Subject == "" ||
			!strings.HasSuffix(entry.Object, tc.id) {
			t.Errorf("entry = %+v, want a successful change of %s", entry, tc.id)
		}

		status, body := serveMaintenance(t, handler, http.MethodDelete, path, "")
		if status != http.StatusNotFound || !strings.Contains(body, "agreement.not-found") ||
			strings.Contains(body, tc.id) {
			t.Errorf("DELETE %s again: status %d, body %s, want 404 with no ID", path, status, body)
		}

		if entry := serverEntries(t, st)[0]; entry.Outcome != audit.OutcomeFailure {
			t.Errorf("entry of the second delete = %+v, want a failure", entry)
		}
	}

	requireAgreementRows(t, st, 0, 1)
}

// TestAgreementRoutesHostileID sends IDs that no row has. The handler refuses
// them before the store, and no row or entry changes.
func TestAgreementRoutesHostileID(t *testing.T) {
	t.Parallel()

	st := openEpochStore(t)
	seedAgreement(t, st)
	before := len(serverEntries(t, st))
	handler := newAgreementHandler(t, st, "")

	for _, route := range []string{signingKeysRoute, adminRecordsRoute} {
		for _, id := range []string{
			"%25", "a%20b", "bat-%0Aa", "bat-%27%20OR%201%3D1", "..%2Fx", "BAT-A", strings.Repeat("a", 300),
		} {
			status, body := serveMaintenance(t, handler, http.MethodDelete, route+"/"+id, "")
			if status != http.StatusBadRequest || !strings.Contains(body, "agreement.invalid-id") {
				t.Errorf("DELETE %s/%s: status %d, body %s, want 400", route, id, status, body)
			}
		}
	}

	requireAgreementRows(t, st, 1, 2)

	if after := len(serverEntries(t, st)); after != before {
		t.Errorf("server entries = %d, want %d for refused IDs", after, before)
	}
}

// agreementCall is one call of a route of the record with the action that it
// needs.
type agreementCall struct {
	method, path, id string
	action           identity.Action
}

func agreementCalls(ids agreementIDs) []agreementCall {
	return []agreementCall{
		{method: http.MethodGet, path: signingKeysRoute, id: "", action: identity.ActionServerReadAudit},
		{method: http.MethodDelete, path: signingKeysRoute, id: ids.key, action: identity.ActionServerManageAudit},
		{method: http.MethodGet, path: adminRecordsRoute, id: "", action: identity.ActionServerReadSettings},
		{
			method: http.MethodDelete,
			path:   adminRecordsRoute,
			id:     ids.token,
			action: identity.ActionServerManageSettings,
		},
	}
}

// TestAgreementRoutesNeedTheirActions proves the authorization of the route
// table.
func TestAgreementRoutesNeedTheirActions(t *testing.T) {
	t.Parallel()

	st := openEpochStore(t)

	for _, call := range agreementCalls(seedAgreement(t, st)) {
		handler := newAgreementHandler(t, st, "", call.action)

		path := strings.TrimSuffix(call.path+"/"+call.id, "/")
		if status, body := serveMaintenance(t, handler, call.method, path, ""); status != http.StatusForbidden {
			t.Errorf("%s %s: status %d, body %s, want 403", call.method, path, status, body)
		}
	}

	requireAgreementRows(t, st, 1, 2)
}

// serveUnrouted calls the handler of call with no route table in front of it.
func serveUnrouted(t *testing.T, handler testHandler, call agreementCall) *httptest.ResponseRecorder {
	t.Helper()

	for _, route := range handler.Routes() {
		if route.Method != call.method || !strings.HasPrefix(route.Path, call.path) {
			continue
		}

		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), call.method, call.path, http.NoBody)
		req.SetPathValue("id", call.id)
		principal := caller("caller", identity.KindPerson, identity.CredentialSession, false)
		route.Serve(rec, req, principal, identity.ServerObject())

		return rec
	}

	t.Fatalf("no route %s %s", call.method, call.path)

	return nil
}

// TestAgreementHandlersAuthorize calls each handler with no route table in
// front of it: the handler refuses the caller itself and writes a denied entry.
func TestAgreementHandlersAuthorize(t *testing.T) {
	t.Parallel()

	st := openEpochStore(t)

	for _, call := range agreementCalls(seedAgreement(t, st)) {
		rec := serveUnrouted(t, newAgreementHandler(t, st, "", call.action), call)
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "recordedAt") {
			t.Errorf("%s %s: status %d, body %s, want 403", call.method, call.path, rec.Code, rec.Body)
		}

		entry := serverEntries(t, st)[0]
		if entry.Outcome != audit.OutcomeDenied || entry.Action != string(call.action) {
			t.Errorf("newest entry = %+v, want a denied %s", entry, call.action)
		}
	}

	requireAgreementRows(t, st, 1, 2)
}

// TestAgreementDeleteKeyInUse proves that a server refuses the delete of the key
// that it signs with, and that a server with signed checkpoints off or with
// another key takes it.
func TestAgreementDeleteKeyInUse(t *testing.T) {
	t.Parallel()

	st := openEpochStore(t)
	ids := seedAgreement(t, st)
	path := signingKeysRoute + "/" + ids.key

	status, body := serveMaintenance(t, newAgreementHandler(t, st, ids.key), http.MethodDelete, path, "")
	if status != http.StatusConflict || !strings.Contains(body, "agreement.key-in-use") ||
		!strings.Contains(body, "--audit-checkpoints=false and without --audit-signing-key-file and "+
			"--audit-verify-keys-file") {
		t.Errorf("DELETE %s: status %d, body %s, want 409 with the setting", path, status, body)
	}

	requireAgreementRows(t, st, 1, 2)

	if entry := serverEntries(t, st)[0]; entry.Outcome != audit.OutcomeFailure ||
		!strings.HasSuffix(entry.Object, ids.key) {
		t.Errorf("newest entry = %+v, want a failed delete", entry)
	}

	status, body = serveMaintenance(t, newAgreementHandler(t, st, "ffffffffffffffff"), http.MethodDelete, path, "")
	if status != http.StatusNoContent {
		t.Errorf("DELETE %s on a server with another key: status %d, body %s, want 204", path, status, body)
	}
}

// agreementScenarios returns the scenarios of the deletes of the record, for the
// check of the header flags.
func agreementScenarios() map[string]headertest.Scenario {
	scenario := func(target func(ids agreementIDs) string) headertest.Scenario {
		return func(t *testing.T) headertest.Probe {
			t.Helper()

			st := openEpochStore(t)
			path := target(seedAgreement(t, st))
			handler := newAgreementHandler(t, st, "")

			return headertest.Probe{
				ETag: "",
				Send: func(headers map[string]string) headertest.Answer {
					req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, path, http.NoBody)
					req.Header.Set("Authorization", "Bearer test-token")

					for name, value := range headers {
						req.Header.Set(name, value)
					}

					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)

					return headertest.Answer{Status: rec.Code, Header: rec.Header(), Body: rec.Body.String()}
				},
				Replayed: nil,
			}
		}
	}

	return map[string]headertest.Scenario{
		"deleteAuditSigningKey": scenario(func(ids agreementIDs) string { return signingKeysRoute + "/" + ids.key }),
		"deleteBootstrapToken":  scenario(func(ids agreementIDs) string { return adminRecordsRoute + "/" + ids.token }),
	}
}

// deleteWithKey sends the delete of path with the Idempotency-Key header.
func deleteWithKey(t *testing.T, handler testHandler, path string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, path, http.NoBody)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Idempotency-Key", "delete-1")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	return rec
}

// wantNoReplay checks that rec refuses the caller and is no stored answer.
func wantNoReplay(t *testing.T, name string, rec *httptest.ResponseRecorder) {
	t.Helper()

	if rec.Code != http.StatusForbidden || replayed(rec) {
		t.Errorf("repeat %s = %d, replayed %t, want 403, false", name, rec.Code, replayed(rec))
	}
}

// recordedAnswer returns the answer of rec for the checks of headertest.
func recordedAnswer(rec *httptest.ResponseRecorder) headertest.Answer {
	return headertest.Answer{Status: rec.Code, Header: rec.Header(), Body: rec.Body.String()}
}

// TestAgreementDeleteKeyReplays proves for each delete that a repeat with the
// same key gets the stored answer and writes nothing, and that a caller without
// the action or without a recent sign-in gets 403 and not the stored answer.
func TestAgreementDeleteKeyReplays(t *testing.T) {
	t.Parallel()

	for _, action := range []identity.Action{identity.ActionServerManageAudit, identity.ActionServerManageSettings} {
		t.Run(string(action), func(t *testing.T) {
			t.Parallel()

			st := openEpochStore(t)
			ids := seedAgreement(t, st)

			operation, path := "deleteAuditSigningKey", signingKeysRoute+"/"+ids.key
			if action == identity.ActionServerManageSettings {
				operation, path = "deleteBootstrapToken", adminRecordsRoute+"/"+ids.token
			}

			// The two handlers have one key wrapper, so they read one record.
			handler, denied := newAgreementHandler(t, st, ""), newAgreementHandler(t, st, "", action)

			first := deleteWithKey(t, handler, path)
			if first.Code != http.StatusNoContent {
				t.Fatalf("DELETE %s = %d %s, want 204", path, first.Code, first.Body)
			}

			written := len(serverEntries(t, st))

			again := deleteWithKey(t, handler, path)
			wantReplayOf(t, first, again)
			headertest.CheckRecord(t, operation, recordedAnswer(first), recordedAnswer(again))

			if got := len(serverEntries(t, st)); got != written {
				t.Errorf("audit entries after the repeat = %d, want %d", got, written)
			}

			wantNoReplay(t, "without the action", deleteWithKey(t, denied, path))

			handler.SetFreshPolicy(freshstep.PolicyFunc(func(context.Context) bool { return true }))
			wantNoReplay(t, "without a recent sign-in", deleteWithKey(t, handler, path))
		})
	}
}

// TestAgreementDeleteInMaintenance proves that a repair works in maintenance
// mode: a delete without a key deletes the row. A delete with a key answers 503
// and changes nothing.
func TestAgreementDeleteInMaintenance(t *testing.T) {
	t.Parallel()

	st := openEpochStore(t)
	ids := seedAgreement(t, st)
	handler := newAgreementHandler(t, st, "")

	if err := st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	paths := []string{signingKeysRoute + "/" + ids.key, adminRecordsRoute + "/" + ids.token}

	for _, path := range paths {
		if rec := deleteWithKey(t, handler, path); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("DELETE %s with a key = %d %s, want 503", path, rec.Code, rec.Body)
		}
	}

	requireAgreementRows(t, st, 1, 2)

	for _, path := range paths {
		if status, body := serveMaintenance(t, handler, http.MethodDelete, path, ""); status != http.StatusNoContent {
			t.Errorf("DELETE %s = %d %s, want 204", path, status, body)
		}
	}

	requireAgreementRows(t, st, 0, 1)
}
