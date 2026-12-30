package tfe_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestInvalidForceUnlockDenial(t *testing.T) {
	t.Parallel()
	for name, attrs := range map[string]string{
		"invalid reason":           `"reason":"private-note\n"`,
		"invalid reason with jobs": `"reason":"private-note\n","jobs":["job-private"]`,
		"mixed selectors":          `"jobs":["job-private"],"reason":"private-note","lock-id":"private-id","lock-holder":"private-holder"`,
		"empty selector":           `"jobs":["job-private"],"reason":"private-note","lock-holder":""`,
		"duplicate jobs":           `"jobs":["job-private","job-private"],"reason":"private-note"`,
		"truncated":                `"jobs":["job-private"],"reason":"private-note`,
		"too large":                `"jobs":["job-private"],"reason":"private-note` + strings.Repeat("x", 1<<20) + `"`,
		"read error":               "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws := heldUnlockWorkspace{newRecordingForceUnlock(nil), namespace.NewID()}
			entries := newTestAudit()
			g := newFakeGuard(nil)
			var cfg unlockSetup
			cfg.who = kindedPrincipal(identity.KindPerson, identity.CredentialAccessToken, "")
			h := cfg.handler(t, ws, g, entries)
			h.UseTestRelease(func(_ context.Context, _ *changehold.Release) error {
				t.Error("unexpected release")
				return nil
			})
			for range 2 {
				rec := httptest.NewRecorder()
				req := invalidUnlockRequest(t, attrs)
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), "private") {
					t.Fatalf("malformed request returned %d or disclosed input", rec.Code)
				}
				checkUnlockDenial(t, entries)
			}
			if len(ws.recorded()) != 0 || len(g.seen) != 0 {
				t.Fatal("invalid body reached a gate or unlock")
			}
		})
	}
}

func checkUnlockDenial(t *testing.T, entries *testAudit) {
	t.Helper()
	if len(entries.entries) != 1 {
		t.Fatalf("got %d entries, want one bounded denial", len(entries.entries))
	}
	e := &entries.entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionUnitWriteForced) ||
		e.Subject != "tester" ||
		e.Namespace != "acme" ||
		e.ObjectID != "ws-test123" {
		t.Fatal("missing forced unlock denial or wrong actor or unit")
	}
	if strings.Contains(fmt.Sprint(e), "private") || !strings.HasPrefix(e.Reason, "invalid force-unlock request") ||
		len(e.Reason) > audit.MaxReasonLen {
		t.Fatal("denial did not use a bounded, redacted reason")
	}
}

func TestMalformedBodyCannotSuppressHoldActorDenial(t *testing.T) {
	t.Parallel()
	ws := heldUnlockWorkspace{newRecordingForceUnlock(nil), namespace.NewID()}
	entries := newTestAudit()
	var cfg unlockSetup
	cfg.who = kindedPrincipal(identity.KindPerson, identity.CredentialAccessToken, "")
	h := cfg.handler(t, ws, newFakeGuard(nil), entries)
	h.UseTestRelease(func(_ context.Context, _ *changehold.Release) error { t.Error("unexpected release"); return nil })
	for _, step := range []struct {
		body   string
		status int
	}{
		{`{"data":{"attributes":{"jobs":[]}}}`, 422},
		{unlockJobs, 403},
	} {
		req := workspaceRequest(t, http.MethodPost, forceUnlockTarget, step.body)
		req.Header.Set("Dustpan-Channel", "agent")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != step.status {
			t.Fatalf("status %d, want %d", rec.Code, step.status)
		}
	}
	if len(entries.entries) != 2 || !strings.HasPrefix(entries.entries[1].Reason, "only a person") {
		t.Fatal("missing actor denial after malformed request")
	}
}

func invalidUnlockRequest(t *testing.T, attrs string) *http.Request {
	t.Helper()
	req := workspaceRequest(t, http.MethodPost, forceUnlockTarget, `{"data":{"attributes":{`+attrs+`}}}`)
	if attrs == "" {
		req.Body = io.NopCloser(iotest.ErrReader(fmt.Errorf("private-transport: %w", io.ErrUnexpectedEOF)))
	}
	return req
}
