package inventory_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

func TestHoldReleaseChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		headers []string
		body    string
		deny    identity.Action
		want    int
	}{
		{"console", []string{"console"}, releaseBody, "", http.StatusNoContent},
		{"agent", []string{"agent"}, releaseBody, "", http.StatusForbidden},
		{"mcp", []string{"MCP"}, releaseBody, "", http.StatusForbidden},
		{"proxy", []string{"mcp-proxy"}, releaseBody, "", http.StatusForbidden},
		{"combined", []string{"console, MCP-Proxy , API"}, releaseBody, "", http.StatusForbidden},
		{"repeated", []string{"console", "agent"}, releaseBody, "", http.StatusForbidden},
		{"before body", []string{"agent"}, "{", "", http.StatusForbidden},
		{"hidden", []string{"agent"}, releaseBody, identity.ActionUnitRead, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var svc releaseStub
			log := newTestAudit()
			serve := holdHandler(t, &svc, wrongIDReader{Reader: nil, row: releaseUnit()}, tc.deny, log)
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(tc.body))
			r.SetPathValue("namespace", "acme")
			r.SetPathValue("unit_id", "ws-1")
			r.Header.Set("Authorization", "Bearer test-token")
			for _, line := range tc.headers {
				r.Header.Add("Dustpan-Channel", line)
			}
			rec := httptest.NewRecorder()
			serve(rec, r)
			checkHoldChannel(t, rec, tc.want, &svc, log)
		})
	}
}

func checkChannelDenial(t *testing.T, rec *httptest.ResponseRecorder, entry *audit.Entry) {
	t.Helper()
	if !strings.Contains(rec.Body.String(), errcode.AccessDenied) || strings.Contains(rec.Body.String(), "private") ||
		entry.Subject != "tester" || entry.ObjectID != "ws-1" || entry.Action != string(identity.ActionUnitWriteForced) ||
		entry.TokenID != "key-1" || entry.PrincipalKind != "person" || strings.Contains(entry.Reason, "private") {
		t.Fatal("wrong denial code, caller, action, unit or reason")
	}
}

func checkHoldChannel(t *testing.T, rec *httptest.ResponseRecorder, want int, svc *releaseStub, log *testAudit) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("got %d, want %d: %s", rec.Code, want, rec.Body)
	}
	if want == http.StatusNoContent {
		if svc.calls != 1 || svc.in == nil ||
			svc.in.By.Channel != audit.ChannelConsole || len(log.entries) != 0 {
			t.Fatal("expected one console release and no refusal")
		}
		return
	}
	if svc.calls != 0 || len(log.entries) != 1 || log.entries[0].Outcome != audit.OutcomeDenied {
		t.Fatal("expected one refusal and no service call")
	}
	if want == http.StatusForbidden {
		checkChannelDenial(t, rec, &log.entries[0])
	}
}
