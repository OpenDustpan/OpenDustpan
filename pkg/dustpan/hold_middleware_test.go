package dustpan_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
)

func TestHoldRoutesRespectMaintenanceAndCORS(t *testing.T) {
	t.Parallel()
	const allowed = "https://console.example.com"
	srv, _ := newBuiltinSQLiteServer(t, filepath.Join(t.TempDir(), "dustpan.db"), dustpan.WithAllowedOrigins(allowed))
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
	})
	ts := httptest.NewServer(startedHandler(t, srv))
	t.Cleanup(ts.Close)
	f := fixture{store: nil, server: ts, srv: srv}
	const base = "/api/dustpan/v1/namespaces/acme/units/ws-1/change-hold"
	for method, path := range map[string]string{http.MethodGet: base, http.MethodPost: base + "/release"} {
		req := httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody)
		req.Header.Set("Origin", allowed)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("Access-Control-Allow-Origin") != allowed {
			t.Fatalf(
				"%s without credentials: status %d, allowed origin %q",
				method,
				rec.Code,
				rec.Header().Get("Access-Control-Allow-Origin"),
			)
		}
	}
	status, _, _ := f.doRaw(t, http.MethodPost, "/api/dustpan/v1/maintenance/enter", "Bearer "+adminToken)
	if status != http.StatusOK {
		t.Fatalf("enter maintenance: status %d", status)
	}
	waitForToolStatus(t, f, http.StatusServiceUnavailable)
	for method, path := range map[string]string{http.MethodGet: base, http.MethodPost: base + "/release"} {
		code, headers, _ := f.doRaw(t, method, path, "")
		if code != http.StatusServiceUnavailable {
			t.Fatalf("%s in maintenance: status %d", method, code)
		}
		checkRetryAfter(t, headers)
	}
}
