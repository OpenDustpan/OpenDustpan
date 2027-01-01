package dustpan_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// oidcProvider returns a valid provider with the ID id.
func oidcProvider(id string) dustpan.OIDCProvider {
	return dustpan.OIDCProvider{
		HTTPClient: nil, ID: id, DisplayName: "Corp", Issuer: "https://idp.example", ClientID: "dustpan",
		ClientSecret: "client-secret-for-tests", Scopes: []string{"profile"}, AutoCreate: true,
	}
}

// TestNewServerSignInSetup proves that NewServer checks the console
// sign-in: the public URL, the provider IDs and the issuer. A valid setup
// starts with no request to the provider.
func TestNewServerSignInSetup(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		publicURL string
		providers []dustpan.OIDCProvider
		want      string
	}{
		{name: "valid", publicURL: "https://dustpan.example", providers: []dustpan.OIDCProvider{oidcProvider("corp")}, want: ""},
		{name: "loopback http", publicURL: "http://127.0.0.1:8080", providers: []dustpan.OIDCProvider{oidcProvider("corp")}, want: ""},
		{name: "no public URL", publicURL: "", providers: []dustpan.OIDCProvider{oidcProvider("corp")}, want: "--public-url"},
		{
			name: "http public URL", publicURL: "http://dustpan.example",
			providers: []dustpan.OIDCProvider{oidcProvider("corp")}, want: "must use https",
		},
		{
			name: "upper-case ID", publicURL: "https://dustpan.example",
			providers: []dustpan.OIDCProvider{oidcProvider("Corp")}, want: "provider ID",
		},
		{
			name: "ID with a colon", publicURL: "https://dustpan.example",
			providers: []dustpan.OIDCProvider{oidcProvider("corp:a")}, want: "provider ID",
		},
		{
			name: "reserved ID of the dev sign-in", publicURL: "https://dustpan.example",
			providers: []dustpan.OIDCProvider{oidcProvider(session.DevProviderID)}, want: "reserved",
		},
		{
			name: "reserved ID of the housekeeping", publicURL: "https://dustpan.example",
			providers: []dustpan.OIDCProvider{oidcProvider("housekeeping")}, want: "reserved",
		},
		{
			name: "same ID two times", publicURL: "https://dustpan.example",
			providers: []dustpan.OIDCProvider{oidcProvider("corp"), oidcProvider("corp")}, want: "two times",
		},
		{
			name: "http issuer", publicURL: "https://dustpan.example",
			providers: []dustpan.OIDCProvider{func() dustpan.OIDCProvider {
				p := oidcProvider("corp")
				p.Issuer = "http://idp.example"

				return p
			}()}, want: "http on a loopback host",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opts := append(auditSinkServerOptions(t, openAuditStore(t)), dustpan.WithPublicURL(tc.publicURL))
			for _, p := range tc.providers {
				opts = append(opts, dustpan.WithOIDCProvider(p))
			}

			_, err := dustpan.NewServer(opts...)

			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("NewServer: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("NewServer error = %v, want one that holds %q", err, tc.want)
			default:
			}
		})
	}
}

// signInServer builds a server on st with the console sign-in of the
// provider corp and the issuer issuer, and a listener of its own.
func signInServer(t *testing.T, st *sqlite.Store, issuer string) (*dustpan.Server, string) {
	t.Helper()

	p := oidcProvider("corp")
	p.Issuer = issuer
	ln := openTestListener(t)

	opts := append(auditSinkServerOptions(t, st),
		dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithOIDCProvider(p), dustpan.WithListener(ln))

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	return srv, ln.Addr().String()
}

// TestRunRefusesAnotherIssuer proves that the first start binds the
// provider ID to its issuer, and that a later start with another issuer
// for the same provider ID fails before it serves.
func TestRunRefusesAnotherIssuer(t *testing.T) {
	t.Parallel()

	st := openAuditStore(t)

	first, addr := signInServer(t, st, "https://idp.example")

	ctx, cancel := context.WithCancel(t.Context())
	done := runServer(ctx, first)
	waitForLive(t, chainServer{srv: first, stop: cancel, base: "http://" + addr})
	cancel()

	if err := <-done; err != nil {
		t.Fatalf("run of the first server: %v", err)
	}

	again, _ := signInServer(t, st, "https://idp.example")

	ctx, cancel = context.WithCancel(t.Context())
	done = runServer(ctx, again)

	select {
	case err := <-done:
		t.Fatalf("run with the same issuer ended: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatalf("run with the same issuer: %v", err)
	}

	moved, _ := signInServer(t, st, "https://other.example")

	// A start that does not refuse serves until the deadline, and then
	// answers nil.
	runCtx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()

	err := moved.Run(runCtx)
	if err == nil || !errors.Is(err, session.ErrIssuerChanged) {
		t.Fatalf("run with another issuer = %v, want ErrIssuerChanged", err)
	}

	if text := err.Error(); !strings.Contains(text, `"https://idp.example"`) ||
		!strings.Contains(text, `"https://other.example"`) {
		t.Fatalf("run with another issuer = %q, want both issuers named", text)
	}
}

// ldapBindServer builds a server on st with the LDAP provider corp-ldap at
// url.
func ldapBindServer(t *testing.T, st *sqlite.Store, url string) *dustpan.Server {
	t.Helper()

	return ldapBindServerWith(t, st, url, "")
}

// ldapBindServerWith is ldapBindServer with the subject attribute subject.
func ldapBindServerWith(t *testing.T, st *sqlite.Store, url, subject string) *dustpan.Server {
	t.Helper()

	p := ldapProvider()
	p.URL, p.Subject = url, subject

	opts := append(auditSinkServerOptions(t, st),
		dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithLDAPProvider(p))

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	return srv
}

// TestStartRefusesAnotherLDAPDirectory proves that the first start binds an
// LDAP provider ID to its directory URL, that a later start with the same
// URL starts, and that a start with another URL for the same ID is refused
// before it serves, with an error that names the ID and both URLs.
func TestStartRefusesAnotherLDAPDirectory(t *testing.T) {
	t.Parallel()

	st := openAuditStore(t)

	if err := ldapBindServer(t, st, "ldaps://ldap.example.org").Start(t.Context()); err != nil {
		t.Fatalf("first start: %v", err)
	}

	if err := ldapBindServer(t, st, "ldaps://ldap.example.org").Start(t.Context()); err != nil {
		t.Fatalf("start with the same URL: %v", err)
	}

	err := ldapBindServer(t, st, "ldaps://ldap.other.example").Start(t.Context())
	if err == nil || !errors.Is(err, session.ErrIssuerChanged) {
		t.Fatalf("start with another URL = %v, want ErrIssuerChanged", err)
	}

	for _, want := range []string{
		`"corp-ldap"`, `"ldaps://ldap.example.org"`, `"ldaps://ldap.other.example"`,
		"POST /api/server/sign-in-providers/corp-ldap/rebind",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("start with another URL = %q, want it to name %s", err, want)
		}
	}
}

// checkOtherSubjectRefused starts twice with the subject attribute first and checks
// that a start with other is refused with both values.
func checkOtherSubjectRefused(t *testing.T, url, first, other string) {
	t.Helper()

	st := openAuditStore(t)

	for range 2 {
		if err := ldapBindServerWith(t, st, url, first).Start(t.Context()); err != nil {
			t.Fatalf("start with %q: %v", first, err)
		}
	}

	err := ldapBindServerWith(t, st, url, other).Start(t.Context())
	if err == nil || !errors.Is(err, session.ErrIssuerChanged) {
		t.Fatalf("start with %q = %v, want ErrIssuerChanged", other, err)
	}

	for _, want := range []string{`"entryUUID"`, `"objectGUID"`, "--ldap-subject"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("start with %q = %q, want it to name %s", other, err, want)
		}
	}
}

// TestStartRefusesAnotherLDAPSubject proves that the first start records the
// configured subject attribute, with entryUUID for an empty setting, and that a
// start with the other attribute is refused with both values.
func TestStartRefusesAnotherLDAPSubject(t *testing.T) {
	t.Parallel()

	const url = "ldaps://ldap.example.org"

	for first, other := range map[string]string{"": "objectGUID", "entryUUID": "objectGUID", "objectGUID": "entryUUID"} {
		t.Run("first "+first, func(t *testing.T) {
			t.Parallel()

			checkOtherSubjectRefused(t, url, first, other)
		})
	}

	st := openAuditStore(t)
	if err := ldapBindServerWith(t, st, url, "").Start(t.Context()); err != nil {
		t.Fatalf("start with no attribute: %v", err)
	}

	if err := ldapBindServerWith(t, st, url, "entryUUID").Start(t.Context()); err != nil {
		t.Errorf("start with the default attribute: %v", err)
	}
}

// TestStartRefusesALostLDAPRecord proves that a start stops when a person of
// an LDAP provider exists and the record of its directory does not, and that a
// rebind lets the server start again.
func TestStartRefusesALostLDAPRecord(t *testing.T) {
	t.Parallel()

	st := openAuditStore(t)
	at := time.Unix(1, 0)

	err := st.CreatePrincipal(t.Context(), principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-zoe", Subject: "corp-ldap:zoe",
		DisplayName: "", Kind: principal.KindPerson, Source: principal.SourceLDAP, Namespace: "", GroupCount: 0,
		BreakGlass: false,
	}, storetest.ServerChange(at, principal.Ref("prn-zoe")))
	if err != nil {
		t.Fatalf("create the person: %v", err)
	}

	err = ldapBindServer(t, st, "ldaps://ldap.example.org").Start(t.Context())
	if err == nil || !errors.Is(err, session.ErrBindingLost) {
		t.Fatalf("start with a lost record = %v, want ErrBindingLost", err)
	}

	if want := "POST /api/server/sign-in-providers/corp-ldap/rebind"; !strings.Contains(err.Error(), want) {
		t.Errorf("start with a lost record = %q, want it to name %s", err, want)
	}

	r, err := dirrebind.New("corp-ldap", "ldaps://ldap.example.org", "entryUUID", "lost record", at)
	if err != nil {
		t.Fatalf("new rebind: %v", err)
	}

	allow := func(context.Context, principal.GroupReads, []string, []string) error { return nil }
	if _, err := st.RebindDirectory(t.Context(), r, storetest.ServerChange(at, "x"), allow); err != nil {
		t.Fatalf("rebind: %v", err)
	}

	if err := ldapBindServer(t, st, "ldaps://ldap.example.org").Start(t.Context()); err != nil {
		t.Fatalf("start after the rebind: %v", err)
	}
}
