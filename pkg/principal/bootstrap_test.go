package principal_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

func TestIsBootstrapSubject(t *testing.T) {
	t.Parallel()

	cases := []struct {
		subject string
		want    bool
	}{
		{subject: "admin", want: true},
		{subject: "admin-2", want: true},
		{subject: "Admin", want: true},
		{subject: "admin1", want: true},
		{subject: "administrator", want: false},
		{subject: "alice", want: false},
		{subject: "", want: false},
	}

	for _, tc := range cases {
		t.Run("subject "+tc.subject, func(t *testing.T) {
			t.Parallel()

			if got := principal.IsBootstrapSubject(tc.subject); got != tc.want {
				t.Fatalf("IsBootstrapSubject(%q) = %v, want %v", tc.subject, got, tc.want)
			}
		})
	}
}

// bootstrapAdmin returns the bootstrap administrator that the real static
// token makes, with the subject admin.
func bootstrapAdmin(t *testing.T) identity.Principal {
	t.Helper()

	token := strings.Repeat("a", 32)

	authn, err := identity.NewStaticToken("admin", token)
	if err != nil {
		t.Fatalf("static token: %v", err)
	}

	p, err := authn.AuthenticateToken(t.Context(), token)
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}

	return p
}

// embedderAdmin returns an administrator of another authenticator. Each
// exported field equals the field of the bootstrap administrator.
func embedderAdmin() identity.Principal {
	return identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject: "admin", DisplayName: "admin", Admin: true,
		TokenID: "", TokenExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
}

// caller returns a principal as an authenticator outside package identity
// makes it.
func caller(kind identity.Kind, credential identity.Credential, change func(p *identity.Principal)) identity.Principal {
	p := embedderAdmin()
	p.Kind, p.Credential = kind, credential
	change(&p)

	return p
}

// TestIsBootstrapIdentity_Callers checks each kind of caller that the server
// can have. Each row that is not the static token has the subject and the
// administrator flag of the bootstrap administrator, which is the worst case.
func TestIsBootstrapIdentity_Callers(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	same := func(*identity.Principal) {}

	var none identity.Principal

	person, service := identity.KindPerson, identity.KindService

	rows := map[string]struct {
		p    identity.Principal
		want bool
	}{
		"the static token":        {p: bootstrapAdmin(t), want: true},
		"another authenticator":   {p: embedderAdmin(), want: false},
		"another one with a kind": {p: caller(person, identity.CredentialAccessToken, same), want: false},
		"no principal":            {p: none, want: false},
		"console session":         {p: caller(person, identity.CredentialSession, same), want: false},
		"trust token": {
			p:    caller(identity.KindWorkload, identity.CredentialTrustToken, same),
			want: false,
		},
		"server principal": {p: caller(service, identity.CredentialServer, same), want: false},
		"agent":            {p: caller(identity.KindAgent, identity.CredentialServer, same), want: false},
		"personal access token": {
			p:    caller(person, identity.CredentialAccessToken, func(p *identity.Principal) { p.TokenID = "tok-a" }),
			want: false,
		},
		"service access token": {
			p:    caller(service, identity.CredentialAccessToken, func(p *identity.Principal) { p.TokenID = "tok-a" }),
			want: false,
		},
		"job token": {
			p:    caller(person, identity.CredentialJobToken, func(p *identity.Principal) { p.JobID = "job-a" }),
			want: false,
		},
		"job token of an empty kind": {
			p:    caller("", "", func(p *identity.Principal) { p.JobID = "job-a" }),
			want: false,
		},
		"temporary administrator": {p: caller("", "", func(p *identity.Principal) {
			p.TemporaryAdministrator, p.TemporaryExpiresAt = true, at
		}), want: false},
	}

	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := principal.IsBootstrapIdentity(tc.p); got != tc.want {
				t.Fatalf("IsBootstrapIdentity = %t, want %t", got, tc.want)
			}
		})
	}
}

// TestIsBootstrapIdentity_Copies changes one field of a copy of the real
// bootstrap administrator. The mark alone does not refuse the copies that
// keep the subject, so each of these rows needs its own condition.
func TestIsBootstrapIdentity_Copies(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	rows := map[string]struct {
		change func(p *identity.Principal)
		mark   bool
	}{
		"another subject":  {change: func(p *identity.Principal) { p.Subject = "alice" }, mark: false},
		"no subject":       {change: func(p *identity.Principal) { p.Subject = "" }, mark: false},
		"no administrator": {change: func(p *identity.Principal) { p.Admin = false }, mark: true},
		"a kind":           {change: func(p *identity.Principal) { p.Kind = identity.KindPerson }, mark: true},
		"a stored token":   {change: func(p *identity.Principal) { p.TokenID = "tok-a" }, mark: true},
		"a credential": {
			change: func(p *identity.Principal) { p.Credential = identity.CredentialSession },
			mark:   true,
		},
		"a job": {change: func(p *identity.Principal) { p.JobID = "job-a" }, mark: true},
		"temporary administrator": {
			change: func(p *identity.Principal) { p.TemporaryAdministrator = true },
			mark:   true,
		},
		"temporary expiry": {change: func(p *identity.Principal) { p.TemporaryExpiresAt = at }, mark: true},
		"token expiry":     {change: func(p *identity.Principal) { p.TokenExpiresAt = at }, mark: true},
	}

	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := bootstrapAdmin(t)
			tc.change(&p)

			if got := p.IsBootstrap(); got != tc.mark {
				t.Errorf("IsBootstrap = %t, want %t", got, tc.mark)
			}

			if principal.IsBootstrapIdentity(p) {
				t.Error("IsBootstrapIdentity = true for a changed copy, want false")
			}
		})
	}
}

// TestIsBootstrapIdentity_Encoded proves that a principal which was encoded
// and decoded is not the bootstrap administrator: a stored text cannot give
// the mark, and a text that names the mark does not give it.
func TestIsBootstrapIdentity_Encoded(t *testing.T) {
	t.Parallel()

	var stored any = bootstrapAdmin(t)

	text, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	if strings.Contains(strings.ToLower(string(text)), "bootstrap") {
		t.Errorf("the encoded principal = %s, want no mark", text)
	}

	forged := strings.TrimSuffix(string(text), "}") + `,"bootstrapSubject":"admin","BootstrapSubject":"admin"}`

	for _, in := range []string{string(text), forged} {
		var p identity.Principal

		var out any = &p
		if err := json.Unmarshal([]byte(in), out); err != nil {
			t.Fatalf("decode: %v", err)
		}

		if p != embedderAdmin() || p.IsBootstrap() || principal.IsBootstrapIdentity(p) {
			t.Errorf("decoded principal = %+v, want the same fields and no mark", p)
		}
	}
}
