package session_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/session"
)

// validCASProvider returns a valid provider in the CAS mode.
func validCASProvider() session.ProviderConfig {
	p := validProviderConfig()
	p.Mode, p.Issuer, p.ClientID, p.SealedSecret, p.Scopes = session.ModeCAS, "", "", nil, nil
	p.CASServerURL, p.CASSubjectAttribute = "https://cas.example/cas", "employeeNumber"

	return p
}

// TestValidateCASProviders proves that a CAS provider needs an https server URL
// and a subject attribute, and has no setting of another mode, and that a
// provider of another mode has no CAS settings.
func TestValidateCASProviders(t *testing.T) {
	t.Parallel()

	for _, attribute := range []string{"employeeNumber", "a", "eduPerson_id.v1-x", "a" + strings.Repeat("b", 63)} {
		p := validCASProvider()
		p.CASSubjectAttribute = attribute

		if err := p.Validate(); err != nil {
			t.Errorf("attribute %q: Validate = %v, want nil", attribute, err)
		}
	}

	userinfo := fakecred.URL("https", "u", "p", "cas.example", "/cas")

	for name, change := range map[string]func(*session.ProviderConfig){
		"no CAS settings":              func(p *session.ProviderConfig) { p.CASServerURL, p.CASSubjectAttribute = "", "" },
		"no subject attribute":         func(p *session.ProviderConfig) { p.CASSubjectAttribute = "" },
		"attribute with a space":       func(p *session.ProviderConfig) { p.CASSubjectAttribute = "a b" },
		"attribute with a line feed":   func(p *session.ProviderConfig) { p.CASSubjectAttribute = "uid\n" },
		"attribute with markup":        func(p *session.ProviderConfig) { p.CASSubjectAttribute = "cas:user" },
		"attribute with a digit first": func(p *session.ProviderConfig) { p.CASSubjectAttribute = "1a" },
		"attribute over 64 bytes": func(p *session.ProviderConfig) {
			p.CASSubjectAttribute = strings.Repeat("a", 65)
		},
		"no server URL":        func(p *session.ProviderConfig) { p.CASServerURL = "" },
		"relative server URL":  func(p *session.ProviderConfig) { p.CASServerURL = "cas.example/cas" },
		"http":                 func(p *session.ProviderConfig) { p.CASServerURL = "http://cas.example/cas" },
		"http on loopback":     func(p *session.ProviderConfig) { p.CASServerURL = "http://127.0.0.1/cas" },
		"user information":     func(p *session.ProviderConfig) { p.CASServerURL = userinfo },
		"query":                func(p *session.ProviderConfig) { p.CASServerURL = "https://cas.example/cas?x=1" },
		"fragment":             func(p *session.ProviderConfig) { p.CASServerURL = "https://cas.example/cas#x" },
		"issuer":               func(p *session.ProviderConfig) { p.Issuer = "https://idp.example" },
		"OAuth endpoint":       func(p *session.ProviderConfig) { p.OAuth.TokenURL = "https://idp.example/token" },
		"client ID":            func(p *session.ProviderConfig) { p.ClientID = "dustpan" },
		"sealed client secret": func(p *session.ProviderConfig) { p.SealedSecret = []byte("sealed") },
		"scope":                func(p *session.ProviderConfig) { p.Scopes = []string{"profile"} },
		"CAS server URL in the oidc mode": func(p *session.ProviderConfig) {
			*p = validProviderConfig()
			p.CASServerURL = "https://cas.example/cas"
		},
		"subject attribute in the oidc mode": func(p *session.ProviderConfig) {
			*p = validProviderConfig()
			p.CASSubjectAttribute = "employeeNumber"
		},
	} {
		p := validCASProvider()
		change(&p)

		err := p.Validate()
		if err == nil || !errors.Is(err, session.ErrInvalidProvider) {
			t.Errorf("%s: Validate = %v, want ErrInvalidProvider", name, err)

			continue
		}

		if strings.Contains(err.Error(), "p@") || strings.Contains(err.Error(), "x=1") {
			t.Errorf("%s: error %q holds a part of the server URL", name, err)
		}
	}
}

// refusedServerURLs are the CAS server URLs whose host the egress rules refuse.
func refusedServerURLs() []string {
	return []string{
		"https://10.0.0.5/cas", "https://169.254.169.254/cas", "https://127.0.0.1/cas", "https://[::1]/cas",
		"https://localhost/cas", "https://cas.localhost/cas", "https://192.168.1.1:8443/cas",
	}
}

// casInput returns the new CAS provider campus with the server URL.
func casInput(serverURL string) session.ProviderInput {
	in := corpInput()
	in.ID, in.Mode, in.Issuer, in.ClientID, in.ClientSecret = "campus", session.ModeCAS, "", "", ""
	in.Scopes, in.CASServerURL, in.CASSubjectAttribute = nil, serverURL, "employeeNumber"

	return in
}

// requireEgressRefusal fails unless err is a refusal of the provider by the
// egress rules.
func requireEgressRefusal(t *testing.T, action string, err error) {
	t.Helper()

	if !errors.Is(err, session.ErrInvalidProvider) || !errors.Is(err, egress.ErrRefused) {
		t.Fatalf("%s = %v, want ErrInvalidProvider of the egress rules", action, err)
	}
}

// TestProviderAdminRefusesACASServerAddress proves that a create and a change
// refuse a CAS server URL that the egress rules refuse, and that the create
// stores and binds nothing.
func TestProviderAdminRefusesACASServerAddress(t *testing.T) {
	t.Parallel()

	for _, serverURL := range refusedServerURLs() {
		t.Run(serverURL, func(t *testing.T) {
			t.Parallel()

			f := newAdminFixture(t)

			_, err := f.admin.Create(t.Context(), sessionCallerEntry(), casInput(serverURL), allowReach)
			requireEgressRefusal(t, "create", err)

			if len(f.store.providers) != 0 || len(f.binder.issuers) != 0 {
				t.Fatalf("the refused create left %v and %v", f.store.providers, f.binder.issuers)
			}

			p, err := f.admin.Create(t.Context(), sessionCallerEntry(), casInput("https://cas.example/cas"), allowReach)
			if err != nil {
				t.Fatalf("create with a public name: %v", err)
			}

			var change session.ProviderChange

			change.Version, change.CASServerURL = p.Version, &serverURL

			_, _, err = f.admin.Update(t.Context(), sessionCallerEntry(), p.ID, change, allowReach)
			requireEgressRefusal(t, "change", err)
		})
	}
}

// TestProviderAdminDisablesARefusedCASServer proves that an administrator can
// disable a stored row whose server URL the egress rules refuse.
func TestProviderAdminDisablesARefusedCASServer(t *testing.T) {
	t.Parallel()

	f := newAdminFixture(t)

	p, err := f.admin.Create(t.Context(), sessionCallerEntry(), casInput("https://cas.example/cas"), allowReach)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	p.CASServerURL = "https://10.0.0.5/cas"
	f.store.providers[p.ID] = p

	off := false

	var disable session.ProviderChange

	disable.Version, disable.Enabled = p.Version, &off

	if _, _, err = f.admin.Update(t.Context(), sessionCallerEntry(), p.ID, disable, allowReach); err != nil {
		t.Fatalf("disable: %v", err)
	}
}

// casBindingProvider returns the CAS provider campus of the session layer.
func casBindingProvider(serverURL, attribute string) session.Provider {
	return session.Provider{
		ID: "campus", Issuer: "", UserinfoURL: "", DirectoryURL: "", DirectorySubject: "", CASServerURL: serverURL,
		CASSubjectAttribute: attribute, HeaderIssuer: "", HeaderKeySource: "",
	}
}

// casBoundAt is the time of each bind of the tests.
func casBoundAt() time.Time { return time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC) }

// TestBindProvidersCAS proves that a CAS provider ID stays with its server and
// its subject attribute: another form of the same URL is the same server, and
// another server or attribute is refused.
func TestBindProvidersCAS(t *testing.T) {
	t.Parallel()

	store := &memoryProviders{err: nil, issuers: map[string]string{}}

	for _, tc := range []struct {
		url, attribute string
		want           error
	}{
		{"https://cas.example/cas", "employeeNumber", nil},
		{"https://CAS.example/cas/", "employeeNumber", nil},
		{"https://cas.example/cas", "employeenumber", session.ErrIssuerChanged},
		{"https://cas.example/cas", "mail", session.ErrIssuerChanged},
		{"https://evil.example/cas", "employeeNumber", session.ErrIssuerChanged},
	} {
		p := casBindingProvider(tc.url, tc.attribute)

		err := session.BindProviders(t.Context(), store, []session.Provider{p}, casBoundAt())
		if !errors.Is(err, tc.want) {
			t.Errorf("bind %s with %s = %v, want %v", tc.url, tc.attribute, err, tc.want)
		}
	}
}

// TestBindProvidersRefusesACASProviderThatIsNotValid sends CAS settings that
// are not valid straight to the session layer, as if the check of the provider
// settings had let them through. Nothing is bound.
func TestBindProvidersRefusesACASProviderThatIsNotValid(t *testing.T) {
	t.Parallel()

	userinfo := fakecred.URL("https", "u", "p", "cas.example", "/cas")

	for _, p := range []session.Provider{
		casBindingProvider("https://cas.example/cas", ""),
		casBindingProvider("", "employeeNumber"),
		casBindingProvider("http://cas.example/cas", "employeeNumber"),
		casBindingProvider(userinfo, "employeeNumber"),
		casBindingProvider("https://cas.example/cas", "a#b"),
	} {
		store := &memoryProviders{err: nil, issuers: map[string]string{}}

		err := session.BindProviders(t.Context(), store, []session.Provider{p}, casBoundAt())
		if err == nil || !errors.Is(err, session.ErrInvalidProvider) || strings.Contains(err.Error(), "p@") {
			t.Errorf("bind %q with %q = %v, want ErrInvalidProvider with no password", p.CASServerURL,
				p.CASSubjectAttribute, err)
		}

		if len(store.issuers) != 0 {
			t.Errorf("a refused bind stored %v", store.issuers)
		}
	}
}
