package session_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// noOAuth returns the empty OAuth settings of a provider in the OIDC mode.
func noOAuth() session.OAuthSettings {
	return session.OAuthSettings{
		AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
		EmailClaim: "",
	}
}

func validProviderConfig() session.ProviderConfig {
	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)

	return session.ProviderConfig{
		CreatedAt:            at,
		UpdatedAt:            at,
		ID:                   "corp",
		Mode:                 session.ModeOIDC,
		Issuer:               "https://idp.example/realms/corp",
		DisplayName:          "Corp",
		ClientID:             "dustpan",
		SealedSecret:         []byte("sealed"),
		Scopes:               []string{"profile"},
		OAuth:                noOAuth(),
		CASServerURL:         "",
		CASSubjectAttribute:  "",
		HeaderPreset:         "",
		HeaderName:           "",
		HeaderIssuer:         "",
		HeaderAudience:       "",
		HeaderKeyURL:         "",
		HeaderSignerARN:      "",
		HeaderClientID:       "",
		HeaderTrustedProxies: nil,
		Version:              1,
		AutoCreate:           true,
		Enabled:              true,
	}
}

func TestProviderConfigValidate(t *testing.T) {
	t.Parallel()

	if err := validProviderConfig().Validate(); err != nil {
		t.Fatalf("valid provider: %v", err)
	}

	for _, tc := range []struct {
		name   string
		change func(*session.ProviderConfig)
	}{
		{"reserved ID of the dev sign-in", func(p *session.ProviderConfig) { p.ID = session.DevProviderID }},
		{"reserved ID of the local users", func(p *session.ProviderConfig) { p.ID = session.LocalProviderID }},
		{"reserved ID of the housekeeping", func(p *session.ProviderConfig) { p.ID = "housekeeping" }},
		{"reserved ID of a sign-in with no person", func(p *session.ProviderConfig) { p.ID = "sign-in" }},
		{"reserved ID of the system", func(p *session.ProviderConfig) { p.ID = "system" }},
		{"upper-case ID", func(p *session.ProviderConfig) { p.ID = "Corp" }},
		{"ID over 32 bytes", func(p *session.ProviderConfig) { p.ID = "a" + strings.Repeat("b", 32) }},
		{"relative issuer", func(p *session.ProviderConfig) { p.Issuer = "idp.example" }},
		{"issuer with a query", func(p *session.ProviderConfig) { p.Issuer = "https://idp.example?x=1" }},
		{"issuer with userinfo", func(p *session.ProviderConfig) { p.Issuer = fakecred.URL("https", "u", "p", "idp.example", "") }},
		{"issuer with opaque userinfo", func(p *session.ProviderConfig) {
			p.Issuer = strings.Replace(fakecred.URL("https", "u", "p", "idp.example", ""), "://", ":", 1)
		}},
		{"issuer with an empty query", func(p *session.ProviderConfig) { p.Issuer = "https://idp.example?" }},
		{"issuer with an empty fragment", func(p *session.ProviderConfig) { p.Issuer = "https://idp.example#" }},
		{"issuer with an upper-case scheme", func(p *session.ProviderConfig) { p.Issuer = "HTTPS://idp.example" }},
		{"issuer with a space", func(p *session.ProviderConfig) { p.Issuer = "https://idp.example/a b" }},
		{"issuer with a backslash", func(p *session.ProviderConfig) { p.Issuer = "https://idp.example/a\\b" }},
		{"issuer with a control character", func(p *session.ProviderConfig) { p.Issuer = "https://idp.example/a\x01b" }},
		{"issuer with no host", func(p *session.ProviderConfig) { p.Issuer = "https://" }},
		{"other scheme", func(p *session.ProviderConfig) { p.Issuer = "ftp://idp.example" }},
		{"http issuer", func(p *session.ProviderConfig) { p.Issuer = "http://idp.example" }},
		{"http issuer with a fragment", func(p *session.ProviderConfig) { p.Issuer = "http://127.0.0.1:9000#x" }},
		{"no display name", func(p *session.ProviderConfig) { p.DisplayName = "" }},
		{"control character", func(p *session.ProviderConfig) { p.DisplayName = "Corp\n" }},
		{"no client ID", func(p *session.ProviderConfig) { p.ClientID = "" }},
		{"no secret", func(p *session.ProviderConfig) { p.SealedSecret = nil }},
		{"version 0", func(p *session.ProviderConfig) { p.Version = 0 }},
		{"update before creation", func(p *session.ProviderConfig) { p.UpdatedAt = p.CreatedAt.Add(-time.Second) }},
		{"scope with a space", func(p *session.ProviderConfig) { p.Scopes = []string{"a b"} }},
		{"empty scope", func(p *session.ProviderConfig) { p.Scopes = []string{""} }},
		{"17 scopes", func(p *session.ProviderConfig) { p.Scopes = strings.Split(strings.Repeat("s ", 17)[:33], " ") }},
	} {
		p := validProviderConfig()
		tc.change(&p)

		err := p.Validate()
		if err == nil || !errors.Is(err, session.ErrInvalidProvider) {
			t.Errorf("%s: Validate = %v, want ErrInvalidProvider", tc.name, err)

			continue
		}

		if strings.Contains(err.Error(), "p@") || strings.Contains(err.Error(), "x=1") {
			t.Errorf("%s: error %q holds a part of the issuer", tc.name, err)
		}
	}

	for _, issuer := range []string{"http://127.0.0.1:9000", "http://localhost:9000/realms/corp", "http://[::1]:9000"} {
		p := validProviderConfig()
		p.Issuer = issuer

		if err := p.Validate(); err != nil {
			t.Errorf("issuer %q on a loopback host: Validate = %v, want nil", issuer, err)
		}
	}

	if got := session.SubjectPrefix("corp"); got != "corp:" {
		t.Fatalf("SubjectPrefix = %q, want corp:", got)
	}
}

// TestReservedProviderIDCoversTheReservedSubjects proves that no provider ID
// composes a subject that the principal rules reserve, or a subject that the
// server writes to the audit log for itself. A new prefix needs its first part
// in ReservedProviderID.
func TestReservedProviderIDCoversTheReservedSubjects(t *testing.T) {
	t.Parallel()

	purposes := principal.HousekeepingPurposes()
	subjects := make([]string, 0, len(purposes)+8)
	subjects = append(subjects, principal.DevAdminSubject, principal.LocalSubjectPrefix+"alice",
		identity.NamespaceServicePrefix+"acme", string(principal.RemovalSourceIdentityProvider)+":corp",
		string(principal.RemovalSourceSCIMToken)+":scim-1", "sign-in:corp", "token:unknown",
		principal.NamespaceSubjectPrefix+"prn-1")

	for _, p := range purposes {
		subjects = append(subjects, p.Subject())
	}

	for _, subject := range subjects {
		id, _, _ := strings.Cut(subject, ":")
		if !session.ReservedProviderID(id) {
			t.Errorf("a provider can have the ID %q and compose %q", id, subject)
		}
	}

	for _, id := range []string{"corp", "devs", "local-directory", "system-idp"} {
		if session.ReservedProviderID(id) {
			t.Errorf("the ID %q is reserved", id)
		}
	}
}
