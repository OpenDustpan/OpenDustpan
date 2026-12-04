package server_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/audit"
)

// TestBreakGlassRotateUnknownOldPasskey sends a rotation of a real
// break-glass account with a valid old passkey ID that the account does not
// hold. The passkey store answers mfa.ErrNotFound, and the handler answers
// 404 with break-glass.not-found. Without the mfa.ErrNotFound branch of
// rotatePasskeyOf, the answer is the code of the passkey routes,
// mfa.passkey-not-found, and this test fails. The passkey service writes one
// denied entry on the passkey, and the account keeps its passkey.
func TestBreakGlassRotateUnknownOldPasskey(t *testing.T) {
	t.Parallel()

	const unknown = "pky-unknown"

	f := newAccessFixture(t)
	f.seedSessionAdmin(t, "admin")
	account := addBreakGlassAccount(t, f)

	body := breakGlassBody(t, map[string]any{"oldPasskey": unknown, "name": "next-key"})
	rec := f.freshPasskeyClient(t, "admin").do(http.MethodPost, breakGlassPath+"/"+account.ID+"/rotate", body)

	if got := decodeErrorBody(t, rec); rec.Code != http.StatusNotFound ||
		got.ErrorCode != errcode.BreakGlassNotFound {
		t.Fatalf("rotate with old passkey %s = %d %s, want 404 with errorCode %s", unknown, rec.Code,
			rec.Body.String(), errcode.BreakGlassNotFound)
	}

	denied := floorEntries(t, f.store, mfasvc.ActionRotateRefused, audit.OutcomeDenied, mfasvc.Object(unknown))
	if len(denied) != 1 {
		t.Fatalf("denied entries on %s = %+v, want 1", mfasvc.Object(unknown), denied)
	}

	checkBreakGlassKeptPasskey(t, f, account)
}

// errPasskeyReadFailed is the store error of the passkey service that
// TestBreakGlassStaleRefusalPasskeyReadFails injects.
var errPasskeyReadFailed = errors.New("select passkeys: the database is not available")

// TestBreakGlassStaleRefusalPasskeyReadFails sends a console session with an
// old sign-in to the add and the rotation, with a passkey service whose read
// of the passkeys fails. The refusal answers the store error, 500 with
// server.internal, and not the enrollment message: the read did not show that
// the person holds no passkey. Without the keyErr branch of
// breakGlassRefusal, the failed read gives no passkeys, the answer names the
// enrollment path, and this test fails.
func TestBreakGlassStaleRefusalPasskeyReadFails(t *testing.T) {
	t.Parallel()

	const enrollPath = "/api/dustpan/v1/me/passkeys/register/begin"

	cases := []struct {
		name string
		path string
		body []byte
	}{
		{"add", breakGlassPath, []byte(breakGlassAddBody)},
		{
			"rotate", breakGlassPath + "/prn-none/rotate",
			breakGlassBody(t, map[string]any{"oldPasskey": "pky-none", "name": "next-key"}),
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			fake := newFakePasskeys(errPasskeyReadFailed)
			f := newFakePasskeyFixture(t, fake)
			f.seedSessionAdmin(t, "admin")

			failures := breakGlassFailureCount(t, f)

			stale := f.passkeyClientOf(t, "admin", f.sessions.Now().Add(-48*time.Hour))
			rec := stale.do(http.MethodPost, c.path, c.body)

			got := decodeErrorBody(t, rec)
			if rec.Code != http.StatusInternalServerError || got.ErrorCode != errcode.ServerInternal {
				t.Fatalf("%s = %d %s, want 500 with errorCode %s", c.name, rec.Code, rec.Body.String(),
					errcode.ServerInternal)
			}

			if strings.Contains(got.Message, enrollPath) {
				t.Fatalf("%s message = %q, want no enrollment path after a failed read", c.name, got.Message)
			}

			expectOneMoreBreakGlassFailure(t, f, failures, c.name+" with a failed passkey read")

			fake.mu.Lock()
			calls := fake.calls
			fake.mu.Unlock()

			if calls != 1 {
				t.Fatalf("%s passkey service calls = %d, want 1: the read of the passkeys only", c.name, calls)
			}
		})
	}
}
