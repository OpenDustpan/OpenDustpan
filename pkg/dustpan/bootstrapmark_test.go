package dustpan_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

const (
	firstAdminOffer   = "/api/server/first-administrator"
	setupAnaDisable   = "/api/server/principals/prn-glass-ana/disable"
	setupOfferBody    = `{"principal":"prn-setup","reason":"first administrator of the new installation"}`
	setupStack        = "/api/stacks/acme/shop/dev"
	setupImportedBody = `{"version":3,"deployment":{"manifest":{"time":"2026-12-01T12:00:00Z","magic":"","version":""}}}`
)

// plainAdmin is the authenticator of an embedder: each exported field of its
// administrator equals the field of the bootstrap administrator.
type plainAdmin struct{ next identity.Authenticator }

func (a plainAdmin) AuthenticateToken(ctx context.Context, token string) (identity.Principal, error) {
	p, err := a.next.AuthenticateToken(ctx, token)
	if err != nil {
		return identity.Principal{}, fmt.Errorf("authenticate: %w", err)
	}

	return identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject: p.Subject, DisplayName: p.DisplayName, Admin: p.Admin, TokenID: p.TokenID,
		TokenExpiresAt: p.TokenExpiresAt, Kind: p.Kind, Credential: p.Credential, JobID: p.JobID,
	}, nil
}

func (plainAdmin) AdminSubjects() []string { return []string{"admin"} }

// setupServer is a new installation with one person and two break-glass
// accounts.
type setupServer struct {
	srv *dustpan.Server
	st  *sqlite.Store
}

// newSetupServer starts the server with the authenticator that wrap makes from
// the static token.
func newSetupServer(t *testing.T, wrap func(*identity.StaticToken) identity.Authenticator) setupServer {
	t.Helper()

	p := newPorts(t)
	at := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)

	for id, glass := range map[string]bool{"prn-setup": false, "prn-glass-ana": true, "prn-glass-ben": true} {
		err := p.st.CreatePrincipal(t.Context(), principal.Principal{
			CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: "local:" + id,
			DisplayName: id, Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
			BreakGlass: glass,
		}, storetest.ServerChange(at, principal.Ref(id)))
		if err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}

	opts := append(fullServerOptions(t, p.st, p.blobs, p.authn), signInOptions(t, p.st)...)
	opts = append(opts,
		dustpan.WithSettings(p.st.SettingStore(), cli.SettingDeclarations(), nil),
		dustpan.WithAuthenticator(wrap(p.authn)))

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	return setupServer{srv: srv, st: p.st}
}

// send sends a request with the admin token through the served handler.
func (s setupServer) send(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+adminToken)

	if strings.HasPrefix(path, "/api/stacks/") {
		req.Header.Set("Authorization", "token "+adminToken)
	}

	rec := httptest.NewRecorder()
	s.srv.UngatedHandler().ServeHTTP(rec, req)

	return rec
}

// entries returns the audit entries of the installation, the newest first.
func (s setupServer) entries(t *testing.T) []audit.Entry {
	t.Helper()

	s.srv.FlushDenials(t.Context())

	list, err := s.st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries: %v", err)
	}

	return list.Entries
}

// disabled reports whether the break-glass account ana is disabled.
func (s setupServer) disabled(t *testing.T) bool {
	t.Helper()

	p, err := s.st.GetPrincipal(t.Context(), "prn-glass-ana")
	if err != nil {
		t.Fatalf("read the account: %v", err)
	}

	return !p.DisabledAt.IsZero()
}

// TestBootstrapTokenSetsUpTheInstallation proves through the served handler
// that the static token does the first tasks of an installation: the code of
// the first administrator, the disable of a break-glass account and the write
// of a state.
func TestBootstrapTokenSetsUpTheInstallation(t *testing.T) {
	t.Parallel()

	s := newSetupServer(t, func(a *identity.StaticToken) identity.Authenticator { return a })

	for _, tc := range []struct {
		path, body string
		want       int
	}{
		{firstAdminOffer, setupOfferBody, http.StatusCreated},
		{setupAnaDisable, "", http.StatusOK},
		{"/api/server/namespaces", `{"name":"acme"}`, http.StatusCreated},
		{"/api/stacks/acme/shop", `{"stackName":"dev"}`, http.StatusOK},
		{setupStack + "/import", setupImportedBody, http.StatusOK},
	} {
		if rec := s.send(t, tc.path, tc.body); rec.Code != tc.want {
			t.Fatalf("POST %s = %d %s, want %d", tc.path, rec.Code, rec.Body, tc.want)
		}
	}

	if !s.disabled(t) {
		t.Error("the break-glass account is enabled, want disabled")
	}
}

// TestEmbedderAdministratorIsNotBootstrap proves through the served handler
// that an administrator of another authenticator with an empty kind and an
// empty credential gets no code of the first administrator and cannot disable
// a break-glass account. Each refusal writes one entry and changes nothing.
func TestEmbedderAdministratorIsNotBootstrap(t *testing.T) {
	t.Parallel()

	s := newSetupServer(t, func(a *identity.StaticToken) identity.Authenticator { return plainAdmin{next: a} })

	for _, tc := range []struct {
		path, body, code, reason string
		want                     int
	}{
		{firstAdminOffer, setupOfferBody, "access.denied", "caller-not-bootstrap", http.StatusForbidden},
		{
			setupAnaDisable, "", errcode.PrincipalBreakGlassNoticeRefused, errcode.PrincipalBreakGlassNoticeRefused,
			http.StatusInternalServerError,
		},
	} {
		before := len(s.entries(t))

		if rec := s.send(t, tc.path, tc.body); rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("POST %s = %d %s, want %d with %s", tc.path, rec.Code, rec.Body, tc.want, tc.code)
		}

		entries := s.entries(t)
		if len(entries) != before+1 {
			t.Fatalf("POST %s wrote %d entries, want 1", tc.path, len(entries)-before)
		}

		if e := entries[0]; e.Outcome == audit.OutcomeSuccess || e.Subject != "admin" ||
			!strings.Contains(fmt.Sprint(e.Reason, e.Changes), tc.reason) {
			t.Errorf("POST %s: entry = %+v, want a refusal of admin with the reason %s", tc.path, e, tc.reason)
		}
	}

	if s.disabled(t) {
		t.Error("the break-glass account is disabled, want enabled")
	}

	// The administrator keeps the rights of the Admin flag.
	if rec := s.send(t, "/api/server/namespaces", `{"name":"acme"}`); rec.Code != http.StatusCreated {
		t.Errorf("create a namespace = %d %s, want 201", rec.Code, rec.Body)
	}
}
