package server_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/pkg/audit"
)

// patchFrom sends a merge patch to the installation settings as a caller at addr.
func (e settingsEnv) patchFrom(t *testing.T, addr, ifMatch, body string) response {
	t.Helper()

	ctx := clientip.WithAddr(t.Context(), netip.MustParseAddr(addr))
	req := httptest.NewRequestWithContext(ctx, http.MethodPatch, settingsURL, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", mergePatchType)
	req.Header.Set("If-Match", ifMatch)
	req.Header.Set(idempotent.Header, sessionKey())

	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)

	return response{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
}

// TestSettingsPatchRefusesAnIPAllowlistLockout sends hostile patches directly
// to the check of the settings handler. Each patch would leave the lists on
// with an installation list that denies every credentialed request or the
// caller. Each answer is a 400 with the fixed code, writes one entry with the
// outcome denied, and leaves the settings as they were.
func TestSettingsPatchRefusesAnIPAllowlistLockout(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		code string
	}{
		{"on with no list", `{"ipAllowlist.enabled":true}`, "ip-allowlist.empty-list"},
		{
			"on with an empty list",
			`{"ipAllowlist.enabled":true,"ipAllowlist.installation":""}`,
			"ip-allowlist.empty-list",
		},
		{
			"on with a list that excludes the caller",
			`{"ipAllowlist.enabled":true,"ipAllowlist.installation":"203.0.113.0/24"}`,
			"ip-allowlist.caller-not-listed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newSettingsEnvWith(t, limitRegistry(t), nil)
			r := e.patchFrom(t, "198.51.100.7", `"0"`, tt.body)

			wantSettingsStatus(t, r, http.StatusBadRequest)

			if !strings.Contains(r.body, `"errorCode":"`+tt.code+`"`) ||
				!strings.Contains(r.body, "ipAllowlist.installation") {
				t.Fatalf("body = %s", r.body)
			}

			entries := serverEntries(t, e.st)
			if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied {
				t.Fatalf("entries = %+v, want one entry with outcome denied", entries)
			}

			after := e.do(t, getCall(settingsURL))
			if after.header.Get("ETag") != `"0"` {
				t.Fatalf(
					"ETag after the refusal = %q, want \"0\": the change must write nothing",
					after.header.Get("ETag"),
				)
			}
		})
	}
}

// TestSettingsPatchAcceptsAnIPAllowlistThatAdmitsTheCaller proves that the
// check refuses only the lockout: the same patch with the caller in the list
// succeeds, and a patch that turns the lists off succeeds with no list.
func TestSettingsPatchAcceptsAnIPAllowlistThatAdmitsTheCaller(t *testing.T) {
	t.Parallel()

	e := newSettingsEnvWith(t, limitRegistry(t), nil)

	r := e.patchFrom(t, "198.51.100.7", `"0"`,
		`{"ipAllowlist.enabled":true,"ipAllowlist.installation":"198.51.100.0/24"}`)
	wantSettingsStatus(t, r, http.StatusOK)

	// Removing the list while the lists stay on is a lockout, with the lists on.
	r = e.patchFrom(t, "198.51.100.7", `"1"`, `{"ipAllowlist.installation":null}`)
	wantSettingsStatus(t, r, http.StatusBadRequest)

	// The recovery step: turn the lists off first.
	r = e.patchFrom(t, "198.51.100.7", `"1"`, `{"ipAllowlist.enabled":false}`)
	wantSettingsStatus(t, r, http.StatusOK)
}

// TestSettingsPatchChecksThePeerNotAForwardedHeader proves that the address
// of the check is the one that the client address resolver gives. A peer that
// is not trusted sends a forwarded header with an address in the list. The
// resolver answers with the address of the peer, so the patch gets
// ip-allowlist.caller-not-listed.
func TestSettingsPatchChecksThePeerNotAForwardedHeader(t *testing.T) {
	t.Parallel()

	resolver, err := clientip.NewResolver(nil, clientip.HeaderXForwardedFor)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}

	probe := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, settingsURL, nil)
	probe.RemoteAddr = "198.51.100.7:4000"
	probe.Header.Set("X-Forwarded-For", "203.0.113.9")

	addr := resolver.Resolve(probe)

	e := newSettingsEnvWith(t, limitRegistry(t), nil)
	r := e.patchFrom(t, addr.String(), `"0"`,
		`{"ipAllowlist.enabled":true,"ipAllowlist.installation":"203.0.113.0/24"}`)

	wantSettingsStatus(t, r, http.StatusBadRequest)

	if !strings.Contains(r.body, `"errorCode":"ip-allowlist.caller-not-listed"`) {
		t.Fatalf("body = %s", r.body)
	}
}
