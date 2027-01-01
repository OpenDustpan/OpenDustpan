package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// breakGlassPath is the path of the add and the list of the break-glass
// accounts.
const breakGlassPath = "/api/dustpan/v1/break-glass/accounts"

// goodKeyText is mfatest.ValidPublicKey, a COSE public key of an accepted
// algorithm, in base64url without padding. TestGoodKeyTextIsTheFixtureKey
// keeps the two equal.
const goodKeyText = "pQECAyYgASFYIGsX0fLhLEJH-Lzm5WOkQPJ3A32BLeszoPShOUXYmMKWIlggT-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU"

// breakGlassAddBody is a valid add of a break-glass account with one
// passkey. The credential ID is three bytes in base64url without padding, and
// the public key is a COSE key of an accepted algorithm.
const breakGlassAddBody = `{"subject":"break-glass:recovery","displayName":"Recovery",` +
	`"name":"recovery-key","credential":"AQID","publicKey":"` + goodKeyText + `","transports":["usb"]}`

// TestGoodKeyTextIsTheFixtureKey proves that goodKeyText is the key of
// mfatest.ValidPublicKey, so the bodies of these tests hold a key that each
// layer accepts.
func TestGoodKeyTextIsTheFixtureKey(t *testing.T) {
	t.Parallel()

	if got := base64.RawURLEncoding.EncodeToString(mfatest.ValidPublicKey()); got != goodKeyText {
		t.Fatalf("mfatest.ValidPublicKey in base64url = %s, want goodKeyText %s", got, goodKeyText)
	}
}

// TestBreakGlassPasskeyKeyRefused sends each bad public key to the add and to
// the rotation. The handler refuses it with 400 and mfa.passkey-invalid before
// it calls the passkey service, so the service is not called and nothing is
// stored. The fake service would accept the key, so only the check of the
// handler stops it.
func TestBreakGlassPasskeyKeyRefused(t *testing.T) {
	t.Parallel()

	const id = "prn-bg-key"

	routes := []struct {
		name   string
		path   string
		fields func(keyText string) map[string]any
	}{
		{name: "add", path: breakGlassPath, fields: func(keyText string) map[string]any {
			return map[string]any{"subject": "break-glass:recovery", "displayName": "Recovery", "publicKey": keyText}
		}},
		{name: "rotation", path: breakGlassPath + "/" + id + "/rotate", fields: func(keyText string) map[string]any {
			return map[string]any{"oldPasskey": "pky-old", "name": "next-key", "publicKey": keyText}
		}},
	}

	for _, c := range mfatest.BadPublicKeys() {
		for _, route := range routes {
			name := route.name + " with " + c.Name
			fields := route.fields(base64.RawURLEncoding.EncodeToString(c.Key))

			t.Run(name, func(t *testing.T) {
				t.Parallel()
				checkBreakGlassKeyRefused(t, name, id, route.path, fields)
			})
		}
	}
}

// checkBreakGlassKeyRefused plants the break-glass record id, sends the body
// fields to path, and proves the 400 with mfa.passkey-invalid and that the
// passkey service takes no call.
func checkBreakGlassKeyRefused(t *testing.T, name, id, path string, fields map[string]any) {
	t.Helper()

	fake := newFakePasskeys(nil)
	f := newFakePasskeyFixture(t, fake)
	f.seedSessionAdmin(t, "admin")

	plantBreakGlassRecord(t, f, id, string(principal.KindPerson), "")

	rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, path, breakGlassBody(t, fields))

	got := decodeErrorBody(t, rec)
	if rec.Code != http.StatusBadRequest || got.ErrorCode != errcode.MFAKeyInvalid {
		t.Fatalf("%s = %d %s, want 400 with errorCode %s", name, rec.Code, rec.Body.String(), errcode.MFAKeyInvalid)
	}

	fake.mu.Lock()
	calls := fake.calls
	fake.mu.Unlock()

	if calls != 0 {
		t.Fatalf("%s passkey service calls = %d, want 0: the handler refuses the key", name, calls)
	}
}

// breakGlassPasskeyDoc is the part of a passkey that this test reads.
type breakGlassPasskeyDoc struct {
	ID string `json:"id"`
}

// breakGlassAccountDoc is the part of the account answer that this test
// reads.
type breakGlassAccountDoc struct {
	ID       string                 `json:"id"`
	Subject  string                 `json:"subject"`
	Passkeys []breakGlassPasskeyDoc `json:"passkeys"`
}

// TestBreakGlassRouteFreshStep proves that the add and the rotation of a
// break-glass account need a fresh authentication: an access token is
// refused with 403 and mfa.fresh-step-required, a console session with an
// old sign-in is refused with the path of a new sign-in, and each refusal
// changes nothing. A console session with a recent sign-in adds the account
// at zero working accounts and then rotates its passkey. With the setting
// freshAuthEnabled off, a stale rotation is still refused.
func TestBreakGlassRouteFreshStep(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seedSessionAdmin(t, "admin")

	old := f.passkeyClientOf(t, "admin", f.sessions.Now().Add(-48*time.Hour))
	account := checkBreakGlassAddFreshStep(t, f, old)
	checkBreakGlassRotateFreshStep(t, f, old, account)
	checkBreakGlassList(t, f)
	checkBreakGlassFreshStepSettingOff(t)
}

// checkBreakGlassAddFreshStep proves the fresh step of the add and returns
// the new account.
func checkBreakGlassAddFreshStep(t *testing.T, f accessFixture, old passkeyClient) breakGlassAccountDoc {
	t.Helper()

	// The access token carries the actions of the route, so only the fresh
	// step can refuse it.
	failures := breakGlassFailureCount(t, f)

	rec := f.asToken(t, "admin", http.MethodPost, breakGlassPath, []byte(breakGlassAddBody))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("access token = %d %s, want 403", rec.Code, rec.Body.String())
	}

	failures = expectOneMoreBreakGlassFailure(t, f, failures, "access token add")

	rec = old.do(http.MethodPost, breakGlassPath, []byte(breakGlassAddBody))

	got := decodeErrorBody(t, rec)
	if rec.Code != http.StatusForbidden || got.ErrorCode != freshErrorCode ||
		got.Reauthenticate != "/api/server/sign-in/corp?fresh=1" {
		t.Fatalf("stale add = %d %s, want 403 with errorCode %s and a path of a new sign-in", rec.Code,
			rec.Body.String(), freshErrorCode)
	}

	// The person has no enrolled passkey, so the refusal names the way to enroll one.
	if !strings.Contains(got.Message, "/api/dustpan/v1/me/passkeys/register/begin") {
		t.Fatalf("stale add message = %q, want the enrollment path", got.Message)
	}

	expectOneMoreBreakGlassFailure(t, f, failures, "stale add")

	// The stale add stored nothing: the same subject is free.
	rec = f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath, []byte(breakGlassAddBody))
	if rec.Code != http.StatusCreated {
		t.Fatalf("fresh add = %d %s, want 201", rec.Code, rec.Body.String())
	}

	var account breakGlassAccountDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &account); err != nil {
		t.Fatalf("decode the account %q: %v", rec.Body.String(), err)
	}

	if account.ID == "" || account.Subject != "break-glass:recovery" || len(account.Passkeys) != 1 ||
		account.Passkeys[0].ID == "" {
		t.Fatalf("account = %+v, want the new account with one passkey", account)
	}

	return account
}

// checkBreakGlassRotateFreshStep proves the fresh step of the rotation.
func checkBreakGlassRotateFreshStep(
	t *testing.T, f accessFixture, old passkeyClient, account breakGlassAccountDoc,
) {
	t.Helper()

	rotatePath := breakGlassPath + "/" + account.ID + "/rotate"
	rotateBody := []byte(`{"oldPasskey":"` + account.Passkeys[0].ID + `","name":"next-key",` +
		`"credential":"BwgJ","publicKey":"` + goodKeyText + `","transports":["nfc"]}`)

	failures := breakGlassFailureCount(t, f)

	rec := f.asToken(t, "admin", http.MethodPost, rotatePath, rotateBody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("access token on the rotation = %d %s, want 403", rec.Code, rec.Body.String())
	}

	failures = expectOneMoreBreakGlassFailure(t, f, failures, "access token rotation")

	rec = old.do(http.MethodPost, rotatePath, rotateBody)
	if got := decodeErrorBody(t, rec); rec.Code != http.StatusForbidden || got.ErrorCode != freshErrorCode {
		t.Fatalf("stale rotation = %d %s, want 403 with errorCode %s", rec.Code, rec.Body.String(), freshErrorCode)
	}

	expectOneMoreBreakGlassFailure(t, f, failures, "stale rotation")

	// The stale rotation kept the old passkey: the same rotation works.
	rec = f.freshPasskeyClient(t, "admin").do(http.MethodPost, rotatePath, rotateBody)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("fresh rotation = %d %s, want 204", rec.Code, rec.Body.String())
	}
}

// breakGlassFailureCount returns the number of failure entries on the
// server object for the manage action. The break-glass routes resolve the
// server object, and the refusal writes its entry on that object.
func breakGlassFailureCount(t *testing.T, f accessFixture) int {
	t.Helper()

	return len(floorEntries(t, f.store, identity.ActionServerManagePrincipals, audit.OutcomeFailure,
		identity.ServerObject().String()))
}

// expectOneMoreBreakGlassFailure fails the test unless the refusal named
// what wrote exactly one failure entry since before, and returns the new
// count.
func expectOneMoreBreakGlassFailure(t *testing.T, f accessFixture, before int, what string) int {
	t.Helper()

	after := breakGlassFailureCount(t, f)
	if after != before+1 {
		t.Fatalf("failure entries on break-glass after the %s = %d, want %d", what, after, before+1)
	}

	return after
}

// checkBreakGlassList proves the live count of the list.
func checkBreakGlassList(t *testing.T, f accessFixture) {
	t.Helper()

	rec := f.freshPasskeyClient(t, "admin").do(http.MethodGet, breakGlassPath, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s, want 200", rec.Code, rec.Body.String())
	}

	var list struct {
		Working int64 `json:"working"`
		Missing int64 `json:"missing"`
		Floor   int   `json:"floor"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode the list %q: %v", rec.Body.String(), err)
	}

	// The new account holds a passkey but no administration grant, so the
	// working count stays at 0 and the list names the two that the floor
	// needs.
	if list.Working != 0 || list.Missing != 2 || list.Floor != 2 {
		t.Fatalf("counts = %+v, want 0 working, 2 missing and the floor 2", list)
	}
}

// checkBreakGlassFreshStepSettingOff checks that with the setting
// freshAuthEnabled off, a break-glass rotation with a stale sign-in is still
// refused with 403 and a denial audit entry. The step is always on for a
// change of a factor. It uses its own fixture, because the setting applies to
// the whole handler.
func checkBreakGlassFreshStepSettingOff(t *testing.T) {
	t.Helper()

	f := newAccessFixture(t)
	f.handler.SetFreshPolicy(freshstep.PolicyFunc(func(context.Context) bool { return false }))
	f.seedSessionAdmin(t, "admin")

	fresh := f.freshPasskeyClient(t, "admin")
	rec := fresh.do(http.MethodPost, breakGlassPath, []byte(breakGlassAddBody))
	if rec.Code != http.StatusCreated {
		t.Fatalf("fresh add = %d %s, want 201", rec.Code, rec.Body.String())
	}

	var account breakGlassAccountDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &account); err != nil {
		t.Fatalf("decode the account %q: %v", rec.Body.String(), err)
	}

	rotatePath := breakGlassPath + "/" + account.ID + "/rotate"
	rotateBody := []byte(`{"oldPasskey":"` + account.Passkeys[0].ID + `","name":"next-key",` +
		`"credential":"BwgJ","publicKey":"` + goodKeyText + `","transports":["nfc"]}`)

	failures := breakGlassFailureCount(t, f)

	stale := f.passkeyClientOf(t, "admin", f.sessions.Now().Add(-48*time.Hour))
	rec = stale.do(http.MethodPost, rotatePath, rotateBody)
	got := decodeErrorBody(t, rec)
	if rec.Code != http.StatusForbidden || got.ErrorCode != freshErrorCode {
		t.Fatalf("stale rotation with the setting off = %d %s, want 403 with errorCode %s",
			rec.Code, rec.Body.String(), freshErrorCode)
	}

	expectOneMoreBreakGlassFailure(t, f, failures, "stale rotation with the setting off")
}

// TestBreakGlassNoFactorNamesEnrollmentPath sends a console session with an old
// sign-in and no enrolled passkey to the add and the rotation. Each refusal
// answers 403 with mfa.fresh-step-required, and its message names the path that
// enrolls a passkey. The admin of the fixture holds no passkey. Removing the
// enrollment text from the refusal of break_glass.go fails this test.
func TestBreakGlassNoFactorNamesEnrollmentPath(t *testing.T) {
	t.Parallel()

	const enrollPath = "/api/dustpan/v1/me/passkeys/register/begin"

	f := newAccessFixture(t)
	f.seedSessionAdmin(t, "admin")

	stale := f.passkeyClientOf(t, "admin", f.sessions.Now().Add(-48*time.Hour))

	cases := []struct {
		name   string
		method string
		path   string
		body   []byte
	}{
		{"add", http.MethodPost, breakGlassPath, []byte(breakGlassAddBody)},
		{
			"rotate", http.MethodPost, breakGlassPath + "/prn-none/rotate",
			breakGlassBody(t, map[string]any{"oldPasskey": "pky-none", "name": "next-key"}),
		},
	}

	for _, c := range cases {
		rec := stale.do(c.method, c.path, c.body)

		got := decodeErrorBody(t, rec)
		if rec.Code != http.StatusForbidden || got.ErrorCode != freshErrorCode {
			t.Fatalf("%s = %d %s, want 403 with errorCode %s", c.name, rec.Code, rec.Body.String(), freshErrorCode)
		}

		if !strings.Contains(got.Message, enrollPath) {
			t.Fatalf("%s message = %q, want the enrollment path %s", c.name, got.Message, enrollPath)
		}
	}
}

// TestBreakGlassStaleCallerWithPasskeyGetsNoEnrollmentPath proves that a
// stale caller who holds a passkey gets the plain fresh-step refusal. The
// enrollment path is only for a person with no factor; without the check of
// the passkeys, the answer would send this caller to enroll a second factor.
func TestBreakGlassStaleCallerWithPasskeyGetsNoEnrollmentPath(t *testing.T) {
	t.Parallel()

	const enrollPath = "/api/dustpan/v1/me/passkeys/register/begin"

	f := newAccessFixture(t)
	f.seedSessionAdmin(t, "admin")

	at := f.sessions.Now().Add(-72 * time.Hour)
	key := mfa.Passkey{
		CreatedAt: at, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "pky-admin", PersonID: "prn-admin", Name: "admin-key",
		CredentialID: []byte{9, 8, 7}, PublicKey: mfatest.ValidPublicKey(),
		Transports: []string{mfa.TransportUSB}, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}
	entry := audit.Entry{
		At: at, Namespace: audit.ServerScope, Subject: "admin", IDPSubject: "", TokenID: "",
		Action: "caller:manage-sign-in", Object: "passkey:pky-admin", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	if _, err := f.store.AddPasskey(t.Context(), key, 0, entry); err != nil {
		t.Fatalf("add the passkey of the caller: %v", err)
	}

	stale := f.passkeyClientOf(t, "admin", f.sessions.Now().Add(-48*time.Hour))

	cases := []struct {
		name   string
		method string
		path   string
		body   []byte
	}{
		{"add", http.MethodPost, breakGlassPath, []byte(breakGlassAddBody)},
		{
			"rotate", http.MethodPost, breakGlassPath + "/prn-none/rotate",
			breakGlassBody(t, map[string]any{"oldPasskey": "pky-none", "name": "next-key"}),
		},
	}

	for _, c := range cases {
		rec := stale.do(c.method, c.path, c.body)

		got := decodeErrorBody(t, rec)
		if rec.Code != http.StatusForbidden || got.ErrorCode != freshErrorCode {
			t.Fatalf("%s = %d %s, want 403 with errorCode %s", c.name, rec.Code, rec.Body.String(), freshErrorCode)
		}

		if strings.Contains(got.Message, enrollPath) {
			t.Fatalf("%s message = %q, want no enrollment path for a caller with a passkey", c.name, got.Message)
		}
	}
}

// breakGlassBody returns the JSON body of an add or a rotation with the
// passkey fields. A rotation sets oldPasskey, an add sets subject.
func breakGlassBody(t *testing.T, fields map[string]any) []byte {
	t.Helper()

	body := map[string]any{
		"name": "recovery-key", "credential": "AQID", "publicKey": goodKeyText, "transports": []string{"usb"},
	}
	maps.Copy(body, fields)

	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the body: %v", err)
	}

	return b
}

// longBase64 returns the base64url form without padding of n bytes.
func longBase64(n int) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, n))
}

// oversizedBreakGlassBody returns a valid add or rotation body that white
// space makes one byte longer than the 16 KiB limit of the route. Without the
// limit, the server decodes it and accepts the change.
func oversizedBreakGlassBody(valid []byte) []byte {
	const limit = 16 * 1024

	pad := limit + 1 - len(valid)

	return append([]byte("{"+strings.Repeat(" ", pad)), valid[1:]...)
}

// breakGlassHostileCase is one hostile body of the add or the rotation: the
// value of one field replaces the valid value. An empty field sends the valid
// body over the size limit instead.
type breakGlassHostileCase struct {
	name  string
	field string
	value any
}

// body returns the hostile body of the case over the valid fields.
func (c breakGlassHostileCase) body(t *testing.T, valid map[string]any) []byte {
	t.Helper()

	fields := maps.Clone(valid)
	if c.field != "" {
		fields[c.field] = c.value
	}

	body := breakGlassBody(t, fields)
	if c.field == "" {
		return oversizedBreakGlassBody(body)
	}

	return body
}

// breakGlassHostileCases returns the hostile bodies. Each row names the guard
// of break_glass.go that it targets.
func breakGlassHostileCases() []breakGlassHostileCase {
	return []breakGlassHostileCase{
		// Guard: the size limit of readBreakGlassBody (maxBreakGlassBodyBytes).
		{"body over the size limit", "", nil},
		// Guard: the transport allowlist of checkTransports.
		{"unknown transport", "transports", []string{"carrier-pigeon"}},
		// Guard: the transport allowlist of checkTransports, with a CR LF value.
		{"transport with CR LF", "transports", []string{"usb\r\nx"}},
		// Guard: the duplicate check of checkTransports.
		{"transport named twice", "transports", []string{"usb", "usb"}},
		// Guard: the length limit of decodePasskeyValue for the credential.
		{"credential over the length limit", "credential", longBase64(mfa.MaxCredentialIDBytes + 1)},
		// Guard: the lower length limit of decodePasskeyValue for the credential.
		{"empty credential", "credential", ""},
		// Guard: the strict base64url decode of decodePasskeyValue.
		{"credential with padding", "credential", "AQI="},
		// Guard: the length limit of decodePasskeyValue for the public key.
		{"public key over the length limit", "publicKey", longBase64(mfa.MaxPublicKeyBytes + 1)},
		// Guard: the ValidatePasskeyName call of passkeyOf.
		{"empty passkey name", "name", ""},
		// Guard: the ValidatePasskeyName call of passkeyOf.
		{"passkey name with a slash", "name", "../key"},
		// Guard: the ValidatePasskeyName call of passkeyOf.
		{"passkey name over the length limit", "name", strings.Repeat("k", 101)},
	}
}

// expectBreakGlassRefusal marks the test failed unless rec answers 413 with
// request.body-too-large for the size row, and 400 with mfa.passkey-invalid
// for each other row. It also asserts one denied audit entry on the
// "break-glass" object for the body refusal, with a reason of one line. The
// cap of the transport value in the reason is TestBreakGlassAddCapsTransportInReason,
// not here. It does not stop the test, so the caller still checks that the
// refusal changed nothing.
func expectBreakGlassRefusal(
	t *testing.T, rec *httptest.ResponseRecorder, c breakGlassHostileCase, st *sqlite.Store,
) {
	t.Helper()

	status, code := http.StatusBadRequest, errcode.MFAKeyInvalid
	if c.field == "" {
		status, code = http.StatusRequestEntityTooLarge, errcode.RequestBodyTooLarge
	}

	if got := decodeErrorBody(t, rec); rec.Code != status || got.ErrorCode != code {
		t.Errorf("answer = %d %s, want %d with errorCode %s", rec.Code, rec.Body.String(), status, code)
	}

	denied := floorEntries(t, st, identity.ActionServerManagePrincipals, audit.OutcomeDenied, "break-glass")
	if len(denied) == 0 || denied[len(denied)-1].Reason == "" {
		t.Errorf("denied entries on break-glass = %+v, want at least one with a reason", denied)
	}

	if len(denied) != 0 {
		reason := denied[len(denied)-1].Reason
		if strings.Contains(reason, "\r") || strings.Contains(reason, "\n") {
			t.Errorf("denied reason = %q, want one line without CR or LF", reason)
		}
	}
}

// breakGlassAccounts returns the accounts of the list route.
func breakGlassAccounts(t *testing.T, f accessFixture) []breakGlassAccountDoc {
	t.Helper()

	rec := f.freshPasskeyClient(t, "admin").do(http.MethodGet, breakGlassPath, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s, want 200", rec.Code, rec.Body.String())
	}

	var list struct {
		Accounts []breakGlassAccountDoc `json:"accounts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode the list %q: %v", rec.Body.String(), err)
	}

	return list.Accounts
}

// TestBreakGlassAddRefusesHostileBody sends each hostile body to the add.
// The handler checks the passkey before it stores the account, so a refusal
// leaves no account. The passkey service validates the passkey before the
// store too, so this test catches a removed handler guard through the denied
// entry on the "break-glass" object: the service writes a failure entry, not
// a denied one.
func TestBreakGlassAddRefusesHostileBody(t *testing.T) {
	t.Parallel()

	for _, c := range breakGlassHostileCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seedSessionAdmin(t, "admin")

			body := c.body(t, map[string]any{"subject": "break-glass:recovery", "displayName": "Recovery"})
			rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath, body)
			expectBreakGlassRefusal(t, rec, c, f.store)

			if accounts := breakGlassAccounts(t, f); len(accounts) != 0 {
				t.Fatalf("accounts = %+v, want none after a refused add", accounts)
			}
		})
	}
}

// TestBreakGlassRotateRefusesHostileBody sends each hostile body to the
// rotation of a real break-glass account. Each refusal keeps the old passkey.
func TestBreakGlassRotateRefusesHostileBody(t *testing.T) {
	t.Parallel()

	for _, c := range breakGlassHostileCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seedSessionAdmin(t, "admin")
			account := addBreakGlassAccount(t, f)

			body := c.body(t, map[string]any{"oldPasskey": account.Passkeys[0].ID, "name": "next-key"})
			rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost,
				breakGlassPath+"/"+account.ID+"/rotate", body)
			expectBreakGlassRefusal(t, rec, c, f.store)

			accounts := breakGlassAccounts(t, f)
			if len(accounts) != 1 || len(accounts[0].Passkeys) != 1 ||
				accounts[0].Passkeys[0].ID != account.Passkeys[0].ID {
				t.Fatalf("accounts = %+v, want the old passkey %s only", accounts, account.Passkeys[0].ID)
			}
		})
	}
}

// TestBreakGlassBodyRefused sends a body that the strict decode of
// readBreakGlassBody refuses to the add and to the rotation: an empty body and
// an otherwise valid body with an unknown field. Each answers 400 with
// request.body-invalid, writes the denied entry of the handler on the
// "break-glass" object, and does not call the service: no account is added and
// the old passkey stays.
func TestBreakGlassBodyRefused(t *testing.T) {
	t.Parallel()

	// unknownField is a field that no break-glass body has.
	unknownField := map[string]any{"extra": "x"}

	rows := []struct {
		name   string
		rotate bool
		fields map[string]any
		large  bool
	}{
		// Guard: the body limit of readBreakGlassBody.
		{name: "add with a body over the limit", rotate: false, fields: nil, large: true},
		{name: "rotation with a body over the limit", rotate: true, fields: nil, large: true},
		// Guard: the decode error check of decodeBody.
		{name: "add with an empty body", rotate: false, fields: nil, large: false},
		// Guard: DisallowUnknownFields of decodeBody.
		{name: "add with an unknown field", rotate: false, fields: unknownField, large: false},
		// Guard: the decode error check of decodeBody.
		{name: "rotation with an empty body", rotate: true, fields: nil, large: false},
		// Guard: DisallowUnknownFields of decodeBody.
		{name: "rotation with an unknown field", rotate: true, fields: unknownField, large: false},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seedSessionAdmin(t, "admin")

			path, oldPasskey := breakGlassPath, ""
			valid := map[string]any{"subject": "break-glass:recovery", "displayName": "Recovery"}

			if row.rotate {
				account := addBreakGlassAccount(t, f)
				path, oldPasskey = breakGlassPath+"/"+account.ID+"/rotate", account.Passkeys[0].ID
				valid = map[string]any{"oldPasskey": oldPasskey, "name": "next-key"}
			}

			var body []byte
			if row.fields != nil {
				maps.Copy(valid, row.fields)
				body = breakGlassBody(t, valid)
			}

			if row.large {
				// The text alone fills the limit, so the body is over it.
				body = []byte(`{"name":"` + strings.Repeat("a", breakGlassBodyLimit) + `"}`)
			}

			rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, path, body)
			if row.large {
				expectBodyTooLarge(t, f, rec, oldPasskey)

				return
			}

			expectBodyRefused(t, f, rec, oldPasskey)
		})
	}
}

// breakGlassBodyLimit is the body limit of the break-glass routes, 16 KiB.
const breakGlassBodyLimit = 16 * 1024

// expectBodyTooLarge proves the refusal of a break-glass body over the limit:
// 413 with request.body-too-large and maxBytes, one denied entry on the
// "break-glass" object, and no change.
func expectBodyTooLarge(t *testing.T, f accessFixture, rec *httptest.ResponseRecorder, oldPasskey string) {
	t.Helper()

	var got apiError
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("answer %q is not an error: %v", rec.Body.String(), err)
	}

	if rec.Code != http.StatusRequestEntityTooLarge ||
		got.ErrorCode != errcode.RequestBodyTooLarge || got.ErrorArgs["maxBytes"] != float64(breakGlassBodyLimit) {
		t.Errorf("answer = %d %s, want 413 with errorCode %s and maxBytes %d", rec.Code, rec.Body.String(),
			errcode.RequestBodyTooLarge, breakGlassBodyLimit)
	}

	expectBodyRefusedEffects(t, f, oldPasskey, "request body too large")
}

// expectBodyRefused proves the refusal of a break-glass body: 400 with
// request.body-invalid, one denied entry of the body check on the
// "break-glass" object, and no change. An empty oldPasskey means an add: no
// account exists. Else the one account keeps only oldPasskey.
func expectBodyRefused(t *testing.T, f accessFixture, rec *httptest.ResponseRecorder, oldPasskey string) {
	t.Helper()

	if got := decodeErrorBody(t, rec); rec.Code != http.StatusBadRequest ||
		got.ErrorCode != errcode.RequestBodyInvalid {
		t.Errorf("answer = %d %s, want 400 with errorCode %s", rec.Code, rec.Body.String(),
			errcode.RequestBodyInvalid)
	}

	expectBodyRefusedEffects(t, f, oldPasskey, "invalid break-glass body")
}

// expectBodyRefusedEffects checks the denied entry of the handler, with a
// reason that starts with reasonPrefix, and that the service did not run.
func expectBodyRefusedEffects(t *testing.T, f accessFixture, oldPasskey, reasonPrefix string) {
	t.Helper()

	denied := floorEntries(t, f.store, identity.ActionServerManagePrincipals, audit.OutcomeDenied,
		"break-glass")
	if len(denied) != 1 || !strings.HasPrefix(denied[0].Reason, reasonPrefix) {
		t.Errorf("denied entries on break-glass = %+v, want one that starts with %q", denied, reasonPrefix)
	}

	accounts := breakGlassAccounts(t, f)
	if oldPasskey == "" {
		if len(accounts) != 0 {
			t.Fatalf("accounts = %+v, want none: the service was called", accounts)
		}

		return
	}

	if len(accounts) != 1 || len(accounts[0].Passkeys) != 1 || accounts[0].Passkeys[0].ID != oldPasskey {
		t.Fatalf("accounts = %+v, want the old passkey %s only: the service was called", accounts, oldPasskey)
	}
}

// addBreakGlassAccount adds a break-glass account with one passkey and
// returns it.
func addBreakGlassAccount(t *testing.T, f accessFixture) breakGlassAccountDoc {
	t.Helper()

	rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath, []byte(breakGlassAddBody))
	if rec.Code != http.StatusCreated {
		t.Fatalf("add = %d %s, want 201", rec.Code, rec.Body.String())
	}

	var account breakGlassAccountDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &account); err != nil {
		t.Fatalf("decode the account %q: %v", rec.Body.String(), err)
	}

	if len(account.Passkeys) != 1 {
		t.Fatalf("account = %+v, want one passkey", account)
	}

	return account
}

// TestBreakGlassRotateRefusesHostilePathID sends a hostile ID in the path of
// the rotation. The handler checks the ID at the boundary, before it asks the
// principal service. Each refusal answers 404 with break-glass.not-found and
// writes one denied entry on the "break-glass" object. The service answers
// 404 for such an ID too, but it names the hostile ID as the object of its
// entry: a row whose guard is removed misses the entry, and fails.
func TestBreakGlassRotateRefusesHostilePathID(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		id   string
	}{
		{"ID over the length limit", "prn-" + strings.Repeat("a", 200)},
		{"ID with CR LF", "prn-x\r\nX-Injected: 1"},
		// The mux cleans a ".." segment with a redirect before the handler
		// runs, so a dot row starts with a dot instead.
		{"ID that starts with a dot", ".prn"},
		{"ID with an encoded slash", "prn-a/../prn-b"},
		{"ID with a space", "prn- x"},
		{"ID with uppercase and unicode", "PRN-éÉ"},
		{"ID with an SQL quote", "prn-x' OR '1'='1"},
		{"ID with a percent sign", "prn-%41"},
		{"ID that starts with a dash", "-prn"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seedSessionAdmin(t, "admin")
			account := addBreakGlassAccount(t, f)

			body := breakGlassBody(t, map[string]any{"oldPasskey": account.Passkeys[0].ID, "name": "next-key"})
			path := breakGlassPath + "/" + url.PathEscape(c.id) + "/rotate"
			rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, path, body)

			if got := decodeErrorBody(t, rec); rec.Code != http.StatusNotFound ||
				got.ErrorCode != errcode.BreakGlassNotFound {
				t.Fatalf("rotate %q = %d %s, want 404 with errorCode %s", c.id, rec.Code, rec.Body.String(),
					errcode.BreakGlassNotFound)
			}

			denied := floorEntries(t, f.store, identity.ActionServerManagePrincipals, audit.OutcomeDenied,
				"break-glass")
			if len(denied) != 1 || denied[0].Reason == "" {
				t.Fatalf("denied entries on break-glass = %+v, want one with a reason", denied)
			}

			// The refusal kept the passkey of the real account.
			accounts := breakGlassAccounts(t, f)
			if len(accounts) != 1 || len(accounts[0].Passkeys) != 1 ||
				accounts[0].Passkeys[0].ID != account.Passkeys[0].ID {
				t.Fatalf("accounts = %+v, want the old passkey %s only", accounts, account.Passkeys[0].ID)
			}
		})
	}
}

// TestBreakGlassRotateRefusesHostileOldPasskey sends a hostile old passkey ID
// in the body of the rotation of a real break-glass account. The handler
// checks the ID at the boundary, before it asks a service. Each refusal
// answers 404 with break-glass.not-found, writes one denied entry on the
// "break-glass" object and keeps the old passkey. The passkey service checks
// the ID too, but it writes no denied entry on that object: a row whose guard
// is removed misses the entry, and fails.
func TestBreakGlassRotateRefusesHostileOldPasskey(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		id   string
	}{
		{"empty ID", ""},
		{"ID over the length limit", "pky-" + strings.Repeat("a", mfa.MaxIDLength)},
		{"ID with CR LF", "pky-x\r\nX-Injected: 1"},
		{"ID with a path", "../pky-x"},
		{"ID with a space", "pky- x"},
		{"ID with uppercase and unicode", "PKY-éÉ"},
		{"ID with an SQL quote", "pky-x' OR '1'='1"},
		{"ID with a NUL byte", "pky-x\x00"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seedSessionAdmin(t, "admin")
			account := addBreakGlassAccount(t, f)

			body := breakGlassBody(t, map[string]any{"oldPasskey": c.id, "name": "next-key"})
			rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath+"/"+account.ID+"/rotate", body)

			if got := decodeErrorBody(t, rec); rec.Code != http.StatusNotFound ||
				got.ErrorCode != errcode.BreakGlassNotFound {
				t.Fatalf("rotate with old passkey %q = %d %s, want 404 with errorCode %s", c.id, rec.Code,
					rec.Body.String(), errcode.BreakGlassNotFound)
			}

			denied := floorEntries(t, f.store, identity.ActionServerManagePrincipals, audit.OutcomeDenied,
				"break-glass")
			if len(denied) != 1 || denied[0].Reason == "" {
				t.Fatalf("denied entries on break-glass = %+v, want one with a reason", denied)
			}

			accounts := breakGlassAccounts(t, f)
			if len(accounts) != 1 || len(accounts[0].Passkeys) != 1 ||
				accounts[0].Passkeys[0].ID != account.Passkeys[0].ID {
				t.Fatalf("accounts = %+v, want the old passkey %s only", accounts, account.Passkeys[0].ID)
			}
		})
	}
}

// TestBreakGlassAddRefusesHostileSubject sends a hostile subject to the add.
// The handler checks the subject at the boundary, before it asks the passkey
// service. Each refusal answers 400, writes one denied entry on the
// "break-glass" object and stores no account. The principal service checks
// the subject too, but its refusal is a failure entry, not a denied one: a
// row whose guard is removed misses the denied entry, and fails.
func TestBreakGlassAddRefusesHostileSubject(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		subject string
	}{
		{"empty subject", ""},
		{"subject over the length limit", "a" + strings.Repeat("b", 255)},
		{"subject with CR LF", "bg\r\nX-Injected: 1"},
		{"subject with a space", "bg x"},
		{"subject that starts with a dot", ".bg"},
		{"subject with unicode", "bg-é"},
		{"subject with an SQL quote", "bg' OR '1'='1"},
		{"subject with a NUL byte", "bg\x00"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seedSessionAdmin(t, "admin")

			body := breakGlassBody(t, map[string]any{"subject": c.subject, "displayName": "Recovery"})
			rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath, body)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("add with subject %q = %d %s, want 400", c.subject, rec.Code, rec.Body.String())
			}

			denied := floorEntries(t, f.store, identity.ActionServerManagePrincipals, audit.OutcomeDenied,
				"break-glass")
			if len(denied) != 1 || denied[0].Reason == "" {
				t.Fatalf("denied entries on break-glass = %+v, want one with a reason", denied)
			}

			if accounts := breakGlassAccounts(t, f); len(accounts) != 0 {
				t.Fatalf("accounts = %+v, want none after a refused add", accounts)
			}
		})
	}
}

// TestBreakGlassAddRefusesHostileDisplayName sends a hostile display name to
// the add. The handler checks it at the boundary. Each refusal answers 400,
// writes one denied entry on the "break-glass" object and stores no account.
// The principal service refuses the same values, but its refusal is a failure
// entry, not a denied one: a row whose guard is removed misses the denied
// entry, and fails.
func TestBreakGlassAddRefusesHostileDisplayName(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		displayName string
	}{
		{"display name over the length limit", strings.Repeat("a", 256)},
		{"display name with CR LF", "Recovery\r\nX-Injected: 1"},
		{"display name with a NUL byte", "Recovery\x00"},
		{"display name with leading white space", " Recovery"},
		{"display name with trailing white space", "Recovery "},
		{"display name with a bidi override", "Recovery\u202eevil"},
		{"display name with a line separator", "Recovery\u2028x"},
		// Rows that only the allowlist refuses: no other check stops them.
		{"display name with markup", "<script>alert(1)</script>"},
		{"display name with a quote", `Recovery"x`},
		{"display name with a backslash", `Recovery\x`},
		{"display name with a symbol", "Recovery \u2620"},
		{"display name with a no-break space", "Recovery\u00a0x"},
		{"display name with two spaces", "Recovery  x"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seedSessionAdmin(t, "admin")

			body := breakGlassBody(t, map[string]any{"subject": "bg-one", "displayName": c.displayName})
			rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath, body)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("add with display name %q = %d %s, want 400", c.displayName, rec.Code, rec.Body.String())
			}

			denied := floorEntries(t, f.store, identity.ActionServerManagePrincipals, audit.OutcomeDenied,
				"break-glass")
			if len(denied) != 1 || denied[0].Reason == "" {
				t.Fatalf("denied entries on break-glass = %+v, want one with a reason", denied)
			}

			if accounts := breakGlassAccounts(t, f); len(accounts) != 0 {
				t.Fatalf("accounts = %+v, want none after a refused add", accounts)
			}
		})
	}
}

// TestBreakGlassAddAcceptsDisplayNames shows that the allowlist of the
// display name keeps the names that a person writes: letters of any script,
// digits, single spaces and the listed punctuation.
func TestBreakGlassAddAcceptsDisplayNames(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"", "Recovery", "Break-glass account 2", "O'Neil, J. (ops)", "Zoë Ångström", "Équipe d'astreinte", "復旧用"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seedSessionAdmin(t, "admin")

			body := breakGlassBody(t, map[string]any{"subject": "bg-one", "displayName": name})
			rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath, body)

			if rec.Code != http.StatusCreated {
				t.Fatalf("add with display name %q = %d %s, want 201", name, rec.Code, rec.Body.String())
			}
		})
	}
}

// TestBreakGlassRotateRefusesOtherRecords sends a rotation to an ID that is
// not a break-glass account of the installation. Each answers 404 with
// break-glass.not-found and writes one denied entry on the record. The
// rotation of the passkey store also answers 404 for a passkey that the
// record does not hold, but it writes no denied entry: a row whose guard is
// removed misses the entry, and fails.
func TestBreakGlassRotateRefusesOtherRecords(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		id   string
	}{
		// Guard: the principal.ErrNotFound branch of breakGlassAccount.
		{"unknown ID", "prn-nobody"},
		// Guard: the BreakGlass flag check of breakGlassAccount. The store
		// refuses a break-glass record that is not a person of the
		// installation, so no row here can reach the kind and the namespace
		// checks of the same line.
		{"person without the break-glass flag", "prn-bob"},
		// Guard: the BreakGlass flag check of breakGlassAccount, on the
		// caller's own record.
		{"the caller without the break-glass flag", "prn-admin"},
		// Guard: the principal.ErrNotFound branch of breakGlassAccount, with
		// an ID of another kind of record.
		{"ID of a passkey", "pky-nothing"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			f := newAccessFixture(t)
			f.seedSessionAdmin(t, "admin")
			account := addBreakGlassAccount(t, f)
			id := c.id

			body := breakGlassBody(t, map[string]any{"oldPasskey": account.Passkeys[0].ID, "name": "next-key"})
			rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath+"/"+id+"/rotate", body)

			if got := decodeErrorBody(t, rec); rec.Code != http.StatusNotFound ||
				got.ErrorCode != errcode.BreakGlassNotFound {
				t.Fatalf("rotate %s = %d %s, want 404 with errorCode %s", id, rec.Code, rec.Body.String(),
					errcode.BreakGlassNotFound)
			}

			denied := floorEntries(t, f.store, identity.ActionServerManagePrincipals, audit.OutcomeDenied,
				principal.Ref(id))
			if len(denied) != 1 || denied[0].Reason == "" {
				t.Fatalf("denied entries on %s = %+v, want one with a reason", principal.Ref(id), denied)
			}

			// The refusal kept the passkey of the real account.
			accounts := breakGlassAccounts(t, f)
			if len(accounts) != 1 || len(accounts[0].Passkeys) != 1 ||
				accounts[0].Passkeys[0].ID != account.Passkeys[0].ID {
				t.Fatalf("accounts = %+v, want the old passkey %s only", accounts, account.Passkeys[0].ID)
			}
		})
	}
}

// plantBreakGlassRecord stores a principal row that holds the break-glass flag
// but is not a break-glass person of the installation, as a row of another
// version would. It uses a second connection to the fixture's database file.
func plantBreakGlassRecord(t *testing.T, f accessFixture, id, kind, namespace string) {
	t.Helper()

	conn, err := sql.Open("sqlite3", f.path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close database: %v", closeErr)
		}
	})

	// The column namespace_id is a foreign key: NULL is the installation, and
	// an ID needs its row.
	if namespace != "" {
		const nsQuery = `INSERT OR IGNORE INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
			VALUES (?, 'eu-west', 1, 0, ?)`

		if _, execErr := conn.ExecContext(t.Context(), nsQuery, namespace, "ns-"+namespace); execErr != nil {
			t.Fatalf("plant namespace %q: %v", namespace, execErr)
		}
	}

	const query = `INSERT INTO principals
		(id, subject, display_name, kind, source, created_at_ms, updated_at_ms, namespace_id, break_glass)
		VALUES (?, ?, '', ?, 'local', 0, 0, ?, 1)`

	// A namespace that the fixture made already keeps its own ID.
	var nsID any
	if namespace != "" {
		row := conn.QueryRowContext(t.Context(), `SELECT id FROM namespaces WHERE name = ?`, namespace)
		if scanErr := row.Scan(&nsID); scanErr != nil {
			t.Fatalf("read the ID of namespace %q: %v", namespace, scanErr)
		}
	}

	if _, execErr := conn.ExecContext(t.Context(), query, id, id, kind, nsID); execErr != nil {
		t.Fatalf("plant break-glass record %q: %v", id, execErr)
	}
}

// breakGlassMalformedCase is a record that holds the break-glass flag but is
// not a break-glass person of the installation.
type breakGlassMalformedCase struct {
	name      string
	id        string
	kind      string
	namespace string
}

// TestBreakGlassRotateRefusesMalformedBreakGlassRecord sends a rotation to a
// record that holds the break-glass flag but is not a person of the
// installation. No port writes such a row, so it stands for data of another
// version. The check of the kind and the namespace of breakGlassAccount refuses
// it with 404 and one denied entry, and keeps the real account unchanged.
func TestBreakGlassRotateRefusesMalformedBreakGlassRecord(t *testing.T) {
	t.Parallel()

	cases := []breakGlassMalformedCase{
		{
			name: "service with the flag", id: "prn-fake-service",
			kind: string(principal.KindService), namespace: "",
		},
		{
			name: "person of a namespace with the flag", id: "prn-fake-ns",
			kind: string(principal.KindPerson), namespace: "acme",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkBreakGlassRotateMalformed(t, tc)
		})
	}
}

func checkBreakGlassRotateMalformed(t *testing.T, tc breakGlassMalformedCase) {
	t.Helper()

	f := newAccessFixture(t)
	f.seedSessionAdmin(t, "admin")
	account := addBreakGlassAccount(t, f)
	plantBreakGlassRecord(t, f, tc.id, tc.kind, tc.namespace)

	body := breakGlassBody(t, map[string]any{"oldPasskey": account.Passkeys[0].ID, "name": "next-key"})
	rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath+"/"+tc.id+"/rotate", body)

	if got := decodeErrorBody(t, rec); rec.Code != http.StatusNotFound || got.ErrorCode != errcode.BreakGlassNotFound {
		t.Fatalf("rotate %s = %d %s, want 404 with errorCode %s", tc.id, rec.Code, rec.Body.String(),
			errcode.BreakGlassNotFound)
	}

	object := principal.Ref(tc.id)
	denied := floorEntries(t, f.store, identity.ActionServerManagePrincipals, audit.OutcomeDenied, object)
	if len(denied) != 1 || denied[0].Reason == "" {
		t.Fatalf("denied entries on %s = %+v, want one with a reason", object, denied)
	}

	checkBreakGlassKeptPasskey(t, f, account)
}

// TestBreakGlassRotateMapsOutsideReach proves the answer of the route when the
// passkey service refuses a rotation with mfa.ErrOutsideReach: 403 with the
// code local-user.outside-reach. The caller passes the checks of the handler,
// so only the service refuses.
func TestBreakGlassRotateMapsOutsideReach(t *testing.T) {
	t.Parallel()

	const id = "prn-bg-reach"

	fake := newFakePasskeys(mfa.ErrOutsideReach)
	f := newFakePasskeyFixture(t, fake)
	f.seedSessionAdmin(t, "admin")
	plantBreakGlassRecord(t, f, id, string(principal.KindPerson), "")

	body := breakGlassBody(t, map[string]any{"oldPasskey": "pky-old", "name": "next-key"})
	rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath+"/"+id+"/rotate", body)

	got := decodeErrorBody(t, rec)
	if rec.Code != http.StatusForbidden || got.ErrorCode != errcode.LocalUserOutsideReach {
		t.Fatalf("rotate = %d %s, want 403 with errorCode %s", rec.Code, rec.Body.String(),
			errcode.LocalUserOutsideReach)
	}

	if !strings.Contains(got.Message, "GET /api/dustpan/v1/me/grants") {
		t.Fatalf("rotate message = %q, want the route that lists the grants of the caller", got.Message)
	}

	if fake.calls != 1 {
		t.Fatalf("service calls = %d, want 1: the handler checks passed", fake.calls)
	}
}

// readFailPrincipals is the SQLite store with a read of one ID that fails with
// a store error that is not principal.ErrNotFound. With an empty failID it
// fails no read. With countFails, the removal of a member fails the way a
// store fails when the floor count of the write cannot run. It embeds the
// concrete store, so each optional method of the store stays visible to the
// principal service.
type readFailPrincipals struct {
	*sqlite.Store

	failID     string
	countFails bool
}

var errPrincipalReadFailed = errors.New("select principal: the database is not available")

// errFloorCountFailed stands for the driver error of a floor count that
// cannot run.
var errFloorCountFailed = errors.New("count working break-glass accounts: the database is not available")

// signInReadFails is the failID that makes the read of the break-glass
// sign-ins fail with a store error.
const signInReadFails = "prn-sign-ins-unreadable"

// LastBreakGlassSignIns fails with principal.ErrBreakGlassUnavailable when
// failID is signInReadFails, as the store answers a read that cannot run.
func (s readFailPrincipals) LastBreakGlassSignIns(ctx context.Context) (map[string]time.Time, error) {
	if s.failID == signInReadFails {
		return nil, fmt.Errorf("read the break-glass sign-ins: %w: %w",
			principal.ErrBreakGlassUnavailable, errPrincipalReadFailed)
	}

	return s.Store.LastBreakGlassSignIns(ctx)
}

func (s readFailPrincipals) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if s.failID != "" && id == s.failID {
		return principal.Principal{}, errPrincipalReadFailed
	}

	return s.Store.GetPrincipal(ctx, id)
}

// RemoveMember fails with principal.ErrBreakGlassUnavailable when countFails
// is set, as the store answers a floor count that cannot run.
func (s readFailPrincipals) RemoveMember(
	ctx context.Context, groupID, principalID string, e audit.Entry,
) error {
	if s.countFails {
		return fmt.Errorf("remove principal %q from group %q: %w: %w",
			principalID, groupID, principal.ErrBreakGlassUnavailable, errFloorCountFailed)
	}

	return s.Store.RemoveMember(ctx, groupID, principalID, e)
}

// TestBreakGlassRotateReadFailureReason makes the read of the principal fail
// with a store error. The denied entry names the failed
// read as its reason, not an ID that names no account. The failing store hides
// the list route of the fixture, so the test does not read the passkeys back.
func TestBreakGlassRotateReadFailureReason(t *testing.T) {
	t.Parallel()

	const id = "prn-unreadable"

	f := newAccessFixtureAll(t, accessFixtureParts{
		entries:  func(st *sqlite.Store) auditStore { return st },
		passkeys: nil, tweak: nil, links: noGitHostLinks,
		ports: accessPorts{collections: nil, settings: nil, authzSettings: nil}, now: nil, logger: nil,
		noSignIn: "", getGrantErr: nil, afterRevoke: nil, tokenList: nil, principalReadFails: id,
		groupCountFails: false, testPeriod: nil,
		beforeTokenWrite: nil,
	})
	f.seedSessionAdmin(t, "admin")
	account := addBreakGlassAccount(t, f)

	body := breakGlassBody(t, map[string]any{"oldPasskey": account.Passkeys[0].ID, "name": "next-key"})
	rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath+"/"+id+"/rotate", body)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("rotate %s = %d %s, want 500", id, rec.Code, rec.Body.String())
	}

	denied := floorEntries(t, f.store, identity.ActionServerManagePrincipals, audit.OutcomeDenied, principal.Ref(id))
	if len(denied) != 1 || denied[0].Reason != "the read of the principal failed" {
		t.Fatalf("denied entries on %s = %+v, want one with the read-failure reason",
			principal.Ref(id), denied)
	}

	checkBreakGlassKeptPasskey(t, f, account)
}

// TestBreakGlassActorWithoutSessionIsFailClosed proves the fail-closed branch
// of breakGlassActor: a request with no console session gives an actor with no
// principal and no sign-in time, and the passkey service refuses that actor
// with one denied entry. The route's fresh check refuses such a request first,
// so this test calls the actor through the export helper without the route.
// The mfasvc no-caller rows (TestBreakGlassRotateGuards/no_caller and
// TestBreakGlassAddPersonGuards/no_caller) prove the same refusal at the
// service layer.
func TestBreakGlassActorWithoutSessionIsFailClosed(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, breakGlassPath, nil)
	caller := identity.Principal{
		Subject: "admin", DisplayName: "admin", Admin: true, TokenID: "",
		TokenExpiresAt: time.Time{}, TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Kind: identity.KindPerson, Credential: identity.CredentialSession, JobID: "",
	}
	entry := audit.Entry{
		At:        time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC),
		Namespace: audit.ServerScope, Subject: "admin", IDPSubject: "",
		TokenID: "", Action: "test", Object: "x", Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "192.0.2.1", UserAgent: "mfasvc-test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "",
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "",
		Origin: nil,
	}

	actor := apiserver.BreakGlassActorForTest(f.handler.Handler, r, entry, caller)
	if actor.PrincipalID != "" || actor.SessionID != "" || !actor.SignedInAt.IsZero() || actor.Fresh {
		t.Fatalf("actor without a session = %+v, want no principal, no session, no sign-in time and no fresh step",
			actor)
	}

	svc := newRoutePasskeys(t, f.store)

	next := mfa.Passkey{
		CreatedAt: time.Time{}, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "", PersonID: "", Name: "", CredentialID: nil, PublicKey: nil,
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}
	err := svc.RotatePasskey(t.Context(), actor, "prn-glass", "pky-old", next)
	if !errors.Is(err, mfa.ErrWrongPerson) {
		t.Fatalf("rotate with the empty actor = %v, want an error that matches %v", err, mfa.ErrWrongPerson)
	}

	denied := floorEntries(t, f.store, mfasvc.ActionRotateRefused, audit.OutcomeDenied, mfasvc.Object("pky-old"))
	if len(denied) != 1 {
		t.Fatalf("denied entries for the empty actor = %d, want 1", len(denied))
	}

	if changes := denied[0].Changes; len(changes) != 1 || changes[0].New != "no caller" {
		t.Fatalf("refusal changes = %+v, want the cause %q", changes, "no caller")
	}
}

// checkBreakGlassKeptPasskey proves that a refusal left the real account with
// its old passkey and no other working credential.
func checkBreakGlassKeptPasskey(t *testing.T, f accessFixture, account breakGlassAccountDoc) {
	t.Helper()

	accounts := breakGlassAccounts(t, f)

	var kept *breakGlassAccountDoc
	for i := range accounts {
		if accounts[i].ID == account.ID {
			kept = &accounts[i]
			break
		}
	}

	if kept == nil || len(kept.Passkeys) != 1 || kept.Passkeys[0].ID != account.Passkeys[0].ID {
		t.Fatalf("accounts = %+v, want the old passkey %s of the real account only", accounts,
			account.Passkeys[0].ID)
	}
}

// TestBreakGlassActorCarriesTheFreshStep checks that the actor of the service
// gets the answer of the check itself, with no help from the wrapper of the
// route: a session with an old sign-in gives no fresh step.
func TestBreakGlassActorCarriesTheFreshStep(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	now := f.sessions.Now()

	for name, tc := range map[string]struct {
		at   time.Time
		want bool
	}{
		"a new sign-in":  {at: now, want: true},
		"an old sign-in": {at: now.Add(-48 * time.Hour), want: false},
	} {
		var (
			caller sessionauth.Caller
			entry  audit.Entry
			who    identity.Principal
		)

		caller.Match.Owner.ID, caller.Match.Session.ID = "prn-admin", "ses-1"
		caller.Match.Session.Provider, caller.Match.Session.AuthTime = "corp", tc.at
		caller.Match.Owner.Kind = principal.KindPerson
		caller.Fresh = sessionauth.FreshFact{MFAAt: time.Time{}, At: tc.at, Kind: session.FreshSSO}

		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, breakGlassPath, nil)

		actor := apiserver.BreakGlassActorForTest(
			f.handler.Handler, apiserver.WithSessionForTest(r, &caller), entry, who,
		)
		if actor.PrincipalID != "prn-admin" || actor.Fresh != tc.want {
			t.Errorf("%s: actor = %+v, want the person with fresh %t", name, actor, tc.want)
		}
	}
}
