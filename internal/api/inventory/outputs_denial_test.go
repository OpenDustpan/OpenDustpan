package inventory_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/requestid"
	"opendustpan.org/opendustpan/pkg/identity"
)

func TestOutputsDenialAudit(t *testing.T) {
	t.Parallel()
	f := newOutputsFixture(t, selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitRead: true}})
	f.states.encrypted["ws-1"] = true
	for range 3 {
		req := httptest.NewRequestWithContext(
			requestid.WithContext(t.Context(), "read-request"),
			http.MethodGet,
			outputsTofu,
			http.NoBody,
		)
		req.RemoteAddr = "192.0.2.3:3456"
		req.Header.Set("Authorization", "token alice-token")
		req.Header.Set("User-Agent", "reader-agent")
		req.Header.Set("X-Forwarded-For", "192.0.2.44")
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "reader-agent") ||
			strings.Contains(rec.Body.String(), "192.0.2.3") {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
	entries := f.audit.denied()
	if len(entries) != 1 || entries[0].SourceIP != "192.0.2.3" || entries[0].UserAgent != "reader-agent" ||
		entries[0].RequestID != "read-request" {
		t.Fatalf("denials = %+v", entries)
	}
}

func TestOutputGrantRefusalPrecedesSharingAudit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, credential string
		want             int
	}{
		{"no credential", "", http.StatusUnauthorized},
		{"forged credential", "token forged", http.StatusUnauthorized},
		{"missing grant", "token alice-token", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newOutputsFixture(
				t,
				selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitReadOutputs: true}},
			)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, outputsTofu, http.NoBody)
			if tc.credential != "" {
				req.Header.Set("Authorization", tc.credential)
			}
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			denials := f.audit.denied()
			for i := range denials {
				if strings.Contains(denials[i].Reason, "read of outputs denied by the check") {
					t.Fatalf("recorded a sharing check before authorization: %v", denials[i])
				}
			}
		})
	}
}
