package registry_test

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

// signedEnv is a published plugin over a session key ring that the test holds.
// Its logs hold every log record of the service and of the handler.
type signedEnv struct {
	publishedPlugin

	ring sessionkeytest.RingHarness
	logs *sessionkeytest.LogBuffer
	off  *atomic.Bool
}

func newSignedEnv(t *testing.T) signedEnv {
	t.Helper()

	ring := sessionkeytest.NewRingHarness(t)

	signer, err := pluginurl.NewSigner(ring.Ring.PurposeKeys(), time.Now)
	if err != nil {
		t.Fatalf("plugin URL signer: %v", err)
	}

	off := &atomic.Bool{}
	authz := fixtureAuthorizers(switchAuthz{off: off}, nil, nil)
	authz.logs = ring.Logs

	return signedEnv{
		publishedPlugin: publishPluginIn(t, newFixtureWithSigner(t, signer, authz)),
		ring:            ring, logs: ring.Logs, off: off,
	}
}

func (e signedEnv) download(t *testing.T, token string) response {
	t.Helper()

	return e.f.call(t, "", http.MethodGet, signedBase+token+"/"+pulumiArchive, nil)
}

// entries returns the entries of acme and of the installation scope, the
// newest first in each scope.
func (e signedEnv) entries(t *testing.T) []audit.Entry {
	t.Helper()

	out := []audit.Entry{}

	for _, scope := range []namespace.Name{"acme", audit.ServerScope} {
		page, err := e.f.store.List(t.Context(), scope, audit.Page{Size: 100, Before: 0})
		if err != nil {
			t.Fatalf("list audit: %v", err)
		}

		out = append(out, page.Entries...)
	}

	return out
}

func changeOf(e *audit.Entry, key string) string {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New
		}
	}

	return ""
}

// signedCase is one end of a download with a URL that verifies.
type signedCase struct {
	name    string
	prepare func(t *testing.T, e signedEnv)
	status  int
	outcome audit.Outcome
	// grants is the value of the grants of the entry: a download that ends
	// before the authorization is complete names none.
	grants string
	// reason is the reason of the entry.
	reason string
}

func signedCases() []signedCase {
	return []signedCase{
		{"a download", func(*testing.T, signedEnv) {}, http.StatusOK, audit.OutcomeSuccess, fixtureGrant, ""},
		{"a damaged archive", func(t *testing.T, e signedEnv) {
			t.Helper()
			e.damage(t)
		}, http.StatusForbidden, audit.OutcomeDenied, fixtureGrant, "stored archive fails its checksum"},
		{"every spool in use", func(t *testing.T, e signedEnv) {
			t.Helper()
			holdPluginSpools(t, e.publishedPlugin, service.DefaultMaxPluginSpools)
		}, http.StatusServiceUnavailable, audit.OutcomeDenied, fixtureGrant, "plugin download capacity is in use (max-plugin-spools)"},
		{"a revoked version", func(t *testing.T, e signedEnv) {
			t.Helper()
			wantCode(t, "revoke", e.f.call(t, "admin", http.MethodPost, lifecyclePath+"/revoke",
				[]byte(`{"reason":"unsafe"}`)), http.StatusNoContent)
		}, http.StatusConflict, audit.OutcomeDenied, fixtureGrant, "version revoked"},
		{
			"a grant that ended", func(_ *testing.T, e signedEnv) { e.off.Store(true) },
			http.StatusNotFound, audit.OutcomeDenied, "", "read-denied",
		},
	}
}

// TestSignedPluginDownload_AuditNamesURL proves that each end of a download
// writes one entry that names the principal of the URL, its issuance ID and the
// session key version that signed it. The SHA-256 check and the spool bound of
// the token route run on the signed route too: no archive byte goes out.
func TestSignedPluginDownload_AuditNamesURL(t *testing.T) {
	t.Parallel()

	for _, tc := range signedCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newSignedEnv(t)
			token := issue(t, e.publishedPlugin)
			issued := e.issueEntry(t)

			tc.prepare(t, e)

			got := e.download(t, token)
			wantCode(t, tc.name, got, tc.status)

			if tc.status != http.StatusOK && strings.Contains(got.body, string(e.archive)) {
				t.Error("the refusal holds archive bytes")
			}

			e.wantDownloadEntry(t, tc, &issued)
		})
	}
}

// issueEntry returns the entry of the issue of a URL.
func (e signedEnv) issueEntry(t *testing.T) audit.Entry {
	t.Helper()

	entries := e.entries(t)

	i := slices.IndexFunc(entries, func(entry audit.Entry) bool { return entry.Reason == "plugin download URL issued" })
	if i < 0 {
		t.Fatal("no entry of the issue")
	}

	return entries[i]
}

func (e signedEnv) wantDownloadEntry(t *testing.T, tc signedCase, issued *audit.Entry) {
	t.Helper()

	entries := slices.DeleteFunc(e.entries(t), func(entry audit.Entry) bool {
		return entry.Reason == issued.Reason || changeOf(&entry, "registry.urlIssuance") == ""
	})
	if len(entries) != 1 {
		t.Fatalf("%d entries of the download, want 1", len(entries))
	}

	entry := &entries[0]
	if entry.Subject != "reader" || entry.Outcome != tc.outcome || entry.Reason != tc.reason {
		t.Errorf(
			"entry = %s %s %q, want reader %s %q",
			entry.Subject,
			entry.Outcome,
			entry.Reason,
			tc.outcome,
			tc.reason,
		)
	}

	for _, key := range []string{"registry.urlIssuance", "registry.urlKeyId", "registry.urlExpiresAt"} {
		if want := changeOf(issued, key); want == "" || changeOf(entry, key) != want {
			t.Errorf("%s = %q, want %q as in the entry of the issue", key, changeOf(entry, key), want)
		}
	}

	if got := changeOf(entry, "registry.readGrants"); got != tc.grants {
		t.Errorf("registry.readGrants = %q, want %q", got, tc.grants)
	}
}

// TestSignedPluginDownload_SessionValueIsNotAToken sends each sealed cookie
// value of the same session key ring to the download route: 403, no archive
// byte, and a denied entry.
func TestSignedPluginDownload_SessionValueIsNotAToken(t *testing.T) {
	t.Parallel()

	e := newSignedEnv(t)
	now := e.ring.Clock.Now()

	var stored session.Session

	stored.ID, stored.PrincipalID, stored.Provider, stored.Generation = "sin-abcdefghij0123456789", "prn-alice", "corp", 1
	stored.CreatedAt, stored.AuthTime = now, now
	claims := sessionauth.ClaimsOf(stored, sessionauth.SignInPasskey, now)

	refresh, err := e.ring.Ring.Sealer().SealRefresh(t.Context(), session.RefreshClaims{Claims: claims, KeyID: ""})
	if err != nil {
		t.Fatalf("SealRefresh: %v", err)
	}

	access, err := e.ring.Ring.Sealer().SealAccess(t.Context(), session.AccessClaims{
		Claims: claims, IssuedAt: now, ExpiresAt: now.Add(session.AccessLifetime), KeyID: "",
	})
	if err != nil {
		t.Fatalf("SealAccess: %v", err)
	}

	for name, value := range map[string]string{"refresh": refresh, "access": access} {
		got := e.download(t, value)
		if got.code != http.StatusForbidden || !strings.Contains(got.body, "registry.signature-invalid") ||
			strings.Contains(got.body, string(e.archive)) || strings.Contains(got.body, value) {
			t.Errorf("%s value = %d %s, want 403 registry.signature-invalid", name, got.code, got.body)
		}
	}

	denied := 0

	for _, entry := range e.entries(t) {
		if entry.Subject == "registry-plugin-url" && entry.Outcome == audit.OutcomeDenied {
			denied++
		}
	}

	if denied == 0 {
		t.Error("no denied entry of the signed URL check")
	}
}

// TestSignedPluginDownload_NoSecretInLogs scans the log records of every level,
// the audit entries and the refusals for the token, its payload and its MAC,
// after a download and after each refusal.
func TestSignedPluginDownload_NoSecretInLogs(t *testing.T) {
	t.Parallel()

	cases := append(signedCases(), signedCase{
		name: "a changed MAC", prepare: nil, status: http.StatusForbidden, outcome: audit.OutcomeDenied, reason: "",
		grants: "",
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newSignedEnv(t)
			token := issue(t, e.publishedPlugin)

			if tc.prepare == nil {
				token = token[:len(token)-43] + strings.Repeat("A", 43)
			} else {
				tc.prepare(t, e)
			}

			got := e.download(t, token)
			wantCode(t, tc.name, got, tc.status)

			if tc.status == http.StatusOK {
				got.body = ""
			}

			e.wantNoToken(t, token, got.body)
		})
	}
}

// wantNoToken fails t when a log record, an audit entry or the refusal holds a
// part of the token.
func (e signedEnv) wantNoToken(t *testing.T, token, refusal string) {
	t.Helper()

	var text strings.Builder

	text.WriteString(e.logs.String())
	text.WriteString(refusal)

	entries := e.entries(t)
	for i := range entries {
		text.WriteString(entryText(entries[i]))
	}

	parts := strings.Split(token, ".")
	for _, secret := range []string{token, parts[2], parts[3]} {
		if strings.Contains(text.String(), secret) {
			t.Error("a log record, an audit entry or a refusal holds a part of the token")
		}
	}
}
