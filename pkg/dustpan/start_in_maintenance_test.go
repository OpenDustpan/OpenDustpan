package dustpan_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/session"
)

// bindTime is the time of the records of the test.
func bindTime() time.Time { return time.Date(2026, time.November, 1, 9, 0, 0, 0, time.UTC) }

// maintenanceProviderDoc is the part of a sign-in provider that shows
// whether it is on.
type maintenanceProviderDoc struct {
	ID        string `json:"id"`
	OffReason string `json:"offReason"`
	Enabled   bool   `json:"enabled"`
}

// askAdmin sends a request with the token of the administrator to srv.
func askAdmin(t *testing.T, srv *dustpan.Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	return rec
}

// wantProviders fails t when a provider of srv has another state.
func wantProviders(t *testing.T, srv *dustpan.Server, enabled bool, reason string) {
	t.Helper()

	var list struct {
		Providers []maintenanceProviderDoc `json:"providers"`
	}

	rec := askAdmin(t, srv, http.MethodGet, "/api/server/sign-in-providers", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || rec.Code != http.StatusOK ||
		len(list.Providers) != 2 {
		t.Fatalf("list = %d %s, %v, want 2 providers", rec.Code, rec.Body.String(), err)
	}

	for _, p := range list.Providers {
		if p.Enabled != enabled || p.OffReason != reason {
			t.Errorf("provider in the list = %+v, want enabled %v and the reason %q", p, enabled, reason)
		}

		var one maintenanceProviderDoc

		rec := askAdmin(t, srv, http.MethodGet, "/api/server/sign-in-providers/"+p.ID, "")
		if err := json.Unmarshal(rec.Body.Bytes(), &one); err != nil || one != p {
			t.Errorf("provider %s = %d %s, %v, want %+v", p.ID, rec.Code, rec.Body.String(), err, p)
		}
	}
}

// wantSignInOff fails t when rec does not refuse a sign-in because the
// provider is off.
func wantSignInOff(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "provider is off") {
		t.Errorf("sign-in = %d %s, want 503 and the text of a provider that is off", rec.Code, rec.Body.String())
	}
}

// wantKeys fails t when the ring of srv does not list n versions.
func wantKeys(t *testing.T, srv *dustpan.Server, n int) {
	t.Helper()

	var ring struct {
		Keys []json.RawMessage `json:"keys"`
	}

	rec := askAdmin(t, srv, http.MethodGet, "/api/dustpan/v1/session-keys", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &ring); err != nil || rec.Code != http.StatusOK || len(ring.Keys) != n {
		t.Fatalf("ring = %d %s, %v, want %d versions", rec.Code, rec.Body.String(), err, n)
	}
}

// TestStartInMaintenanceWithAnEmptyStore proves that a server starts in
// maintenance mode when the store holds no session key and no record of a
// sign-in provider, and that it writes neither in the mode. Each provider is
// off and each sign-in through it is refused. The administrator leaves the
// mode with an access token, and the server then makes the key and records
// the providers with no restart.
func TestStartInMaintenanceWithAnEmptyStore(t *testing.T) {
	t.Parallel()

	st := openAuditStore(t)
	if err := st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	srv, err := dustpan.NewServer(append(auditSinkServerOptions(t, st),
		dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithOIDCProvider(oidcProvider("corp")),
		dustpan.WithLDAPProvider(ldapProvider()))...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start in maintenance mode = %v, want nil", err)
	}

	wantKeys(t, srv, 0)
	wantProviders(t, srv, false, "issuer-not-recorded")

	wantSignInOff(t, askAdmin(t, srv, http.MethodGet, "/api/server/sign-in/corp", ""))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/dustpan/v1/sign-in/providers/corp-ldap/password", strings.NewReader(`{"userName":"ada","password":"pw"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://dustpan.example")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	wantSignInOff(t, rec)

	// The next try in the mode changes nothing.
	srv.BindWaitingProvidersOnce(t.Context())
	wantProviders(t, srv, false, "issuer-not-recorded")

	if rec := askAdmin(t, srv, http.MethodPost, "/api/dustpan/v1/maintenance/leave", ""); rec.Code != http.StatusOK {
		t.Fatalf("leave maintenance mode with an access token = %d %s, want 200", rec.Code, rec.Body.String())
	}

	srv.BindWaitingProvidersOnce(t.Context())
	wantProviders(t, srv, true, "")
	wantKeys(t, srv, 1)

	if got, err := st.BindProvider(t.Context(), "corp", "https://other.example", bindTime()); err != nil ||
		got != "https://idp.example" {
		t.Fatalf("recorded issuer = %q, %v, want the issuer of the configuration", got, err)
	}
}

// TestStartInMaintenanceRefusesAChangedIssuer proves that a changed issuer
// stops a start in maintenance mode, also after a provider with no record.
func TestStartInMaintenanceRefusesAChangedIssuer(t *testing.T) {
	t.Parallel()

	st := openAuditStore(t)
	if _, err := st.BindProvider(t.Context(), "corp", "https://old.example", bindTime()); err != nil {
		t.Fatalf("bind: %v", err)
	}

	if err := st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	srv, err := dustpan.NewServer(append(auditSinkServerOptions(t, st),
		dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithOIDCProvider(oidcProvider("anew")),
		dustpan.WithOIDCProvider(oidcProvider("corp")))...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	if err := srv.Start(t.Context()); !errors.Is(err, session.ErrIssuerChanged) {
		t.Fatalf("Start = %v, want %v", err, session.ErrIssuerChanged)
	}
}

// TestAnIssuerThatAnotherInstanceRecordedKeepsTheProviderOff proves that a
// provider that waits for the end of the mode stays off when another instance
// recorded another issuer first, and that the list shows the reason.
func TestAnIssuerThatAnotherInstanceRecordedKeepsTheProviderOff(t *testing.T) {
	t.Parallel()

	st := openAuditStore(t)
	if err := st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	srv, err := dustpan.NewServer(append(auditSinkServerOptions(t, st),
		dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithOIDCProvider(oidcProvider("corp")),
		dustpan.WithOIDCProvider(oidcProvider("two")))...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if err := st.SetState(t.Context(), maintenance.StateNormal); err != nil {
		t.Fatalf("leave maintenance mode: %v", err)
	}

	for _, id := range []string{"corp", "two"} {
		if _, err := st.BindProvider(t.Context(), id, "https://other.example", bindTime()); err != nil {
			t.Fatalf("bind of another instance: %v", err)
		}
	}

	srv.BindWaitingProvidersOnce(t.Context())
	wantProviders(t, srv, false, "issuer-changed")

	wantSignInOff(t, askAdmin(t, srv, http.MethodGet, "/api/server/sign-in/corp", ""))
}
