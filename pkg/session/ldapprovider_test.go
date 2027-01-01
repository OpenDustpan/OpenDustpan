package session_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/directoryconf"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

const directoryURL = "ldaps://dir.example.org"

// TestLDAPProviderConfig checks the rules of the settings of an LDAP provider
// that every store applies, without the check of the installation.
func TestLDAPProviderConfig(t *testing.T) {
	t.Parallel()

	good := func() session.ProviderConfig { return sessiontest.NewDirectoryConfig("corp", directoryURL) }
	if err := good().Validate(); err != nil {
		t.Fatalf("a valid provider: %v", err)
	}

	edit := func(change func(*directoryconf.Settings)) func(*session.ProviderConfig) {
		return func(p *session.ProviderConfig) { p.Directory = editDirectory(t, p.Directory, change) }
	}

	for name, change := range map[string]func(*session.ProviderConfig){
		"no settings":           func(p *session.ProviderConfig) { p.Directory = nil },
		"an issuer":             func(p *session.ProviderConfig) { p.Issuer = "https://idp.example" },
		"a client ID":           func(p *session.ProviderConfig) { p.ClientID = "x" },
		"a client secret":       func(p *session.ProviderConfig) { p.SealedSecret = []byte("x") },
		"a scope":               func(p *session.ProviderConfig) { p.Scopes = []string{"x"} },
		"an endpoint":           func(p *session.ProviderConfig) { p.OAuth.TokenURL = "https://x.example" },
		"another mode":          func(p *session.ProviderConfig) { p.Mode = session.ModeSAML },
		"no URL":                edit(func(s *directoryconf.Settings) { s.URL = "" }),
		"a URL in another form": edit(func(s *directoryconf.Settings) { s.URL = "ldaps://DIR.example.org" }),
		"a URL that is no LDAP": edit(func(s *directoryconf.Settings) { s.URL = "https://dir.example.org" }),
		"a host with a zone":    edit(func(s *directoryconf.Settings) { s.URL = "ldaps://[fe80::1%25eth0]" }),
		"the subject mail":      edit(func(s *directoryconf.Settings) { s.Subject = "mail" }),
		"no bind DN":            edit(func(s *directoryconf.Settings) { s.BindDN = "" }),
		"no password reference": edit(func(s *directoryconf.Settings) { s.PasswordRef = "" }),
		"no base DN":            edit(func(s *directoryconf.Settings) { s.BaseDN = "" }),
		"no filter":             edit(func(s *directoryconf.Settings) { s.UserFilter = "" }),
		"no group source":       edit(func(s *directoryconf.Settings) { s.Groups = "" }),
		"a long filter":         edit(func(s *directoryconf.Settings) { s.UserFilter = strings.Repeat("a", 1025) }),
		"a line break in a DN":  edit(func(s *directoryconf.Settings) { s.BaseDN = "a\nb" }),
		"a filter that is bytes": func(p *session.ProviderConfig) {
			p.Directory = bytes.Replace(p.Directory, []byte("(objectClass=group)"), []byte("\xff"), 1)
		},
		"an unknown setting": func(p *session.ProviderConfig) {
			p.Directory = append([]byte(`{"skipTLS":true,`), p.Directory[1:]...)
		},
		"two documents": func(p *session.ProviderConfig) { p.Directory = append(p.Directory, p.Directory...) },
		"no document":   func(p *session.ProviderConfig) { p.Directory = []byte("null") },
		"a long bundle": edit(func(s *directoryconf.Settings) { s.CABundle = strings.Repeat("a", 64<<10+1) }),
		"many disabled values": edit(func(s *directoryconf.Settings) {
			s.DisabledValues = strings.Fields("a b c d e f g h i j k l m n o p q")
		}),
		"an empty value":   edit(func(s *directoryconf.Settings) { s.DisabledValues = []string{""} }),
		"no failure limit": edit(func(s *directoryconf.Settings) { s.SubjectFailureLimit = 0 }),
	} {
		p := good()
		change(&p)

		if err := p.Validate(); !errors.Is(err, session.ErrInvalidProvider) {
			t.Errorf("%s: %v, want ErrInvalidProvider", name, err)
		}
	}

	oidc := good()
	oidc.Mode, oidc.Issuer, oidc.ClientID, oidc.SealedSecret = session.ModeOIDC, "https://i.example", "c", []byte("s")

	if err := oidc.Validate(); !errors.Is(err, session.ErrInvalidProvider) {
		t.Errorf("an OpenID Connect provider with a directory: %v, want ErrInvalidProvider", err)
	}

	want := session.Provider{
		ID:                  "corp",
		Issuer:              "",
		UserinfoURL:         "",
		DirectoryURL:        directoryURL,
		DirectorySubject:    "objectGUID",
		CASServerURL:        "",
		CASSubjectAttribute: "",
		HeaderIssuer:        "",
		HeaderKeySource:     "",
	}
	if got := good().Binding(); got != want {
		t.Errorf("binding = %+v, want %+v", got, want)
	}
}

// directoryInput returns the input of the stored LDAP provider id.
func directoryInput(id string, urls ...string) session.ProviderInput {
	url := directoryURL
	if len(urls) > 0 {
		url = urls[0]
	}
	p := sessiontest.NewDirectoryConfig(id, url)

	return session.ProviderInput{
		ID:                   id,
		Mode:                 session.ModeLDAP,
		Issuer:               "",
		DisplayName:          "Directory",
		ClientID:             "",
		ClientSecret:         "",
		Scopes:               nil,
		OAuth:                noOAuth(),
		Directory:            p.Directory,
		AutoCreate:           true,
		Enabled:              true,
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
	}
}

// errCheck is the refusal of the installation.
var errCheck = errors.New("the installation refuses the directory")

// TestLDAPProviderCreateHostile sends hostile creates to the service of the
// providers with no check of the HTTP layer before it.
func TestLDAPProviderCreateHostile(t *testing.T) {
	t.Parallel()

	var refuse error

	f := newAdminFixtureWith(t, func(context.Context, session.ProviderConfig) error { return refuse }, "static")
	ctx := t.Context()

	create := func(in session.ProviderInput) error {
		_, err := f.admin.Create(ctx, sessionCallerEntry(), in, allowReach)

		return err
	}

	withSecret := directoryInput("corp")
	withSecret.ClientSecret = "x"

	refuse = errCheck

	if err := create(directoryInput("corp")); !errors.Is(err, errCheck) {
		t.Errorf("create that the installation refuses = %v, want its error", err)
	}

	refuse = nil

	for name, tc := range map[string]struct {
		in   session.ProviderInput
		want error
	}{
		"client secret": {withSecret, session.ErrInvalidProvider},
		"static ID":     {directoryInput("static"), session.ErrProviderStatic},
	} {
		if err := create(tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}

	if len(f.store.providers) != 0 || len(f.binder.issuers) != 0 {
		t.Fatalf("stored %v and recorded %v, want nothing", f.store.providers, f.binder.issuers)
	}

	if err := create(directoryInput("corp")); err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := create(directoryInput("second")); !errors.Is(err, session.ErrDirectoryInUse) {
		t.Errorf("create with a used URL = %v, want ErrDirectoryInUse", err)
	}

	if _, recorded := f.binder.issuers["second"]; recorded {
		t.Error("the refused create recorded its ID")
	}

	none := newAdminFixture(t)
	if _, err := none.admin.Create(ctx, sessionCallerEntry(), directoryInput("corp"), nil); !errors.Is(
		err, session.ErrInvalidProvider,
	) {
		t.Errorf("create on a server with no check = %v, want ErrInvalidProvider", err)
	}
}

// TestLDAPProviderUpdateHostile sends hostile changes to the service of the
// providers with no check of the HTTP layer before it.
func TestLDAPProviderUpdateHostile(t *testing.T) {
	t.Parallel()

	var refuse error

	f := newAdminFixtureWith(t, func(context.Context, session.ProviderConfig) error { return refuse })
	ctx := t.Context()

	if _, err := f.admin.Create(ctx, sessionCallerEntry(), directoryInput("corp"), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	other, value := "ldaps://evil.example.org", "x"

	for name, tc := range map[string]struct {
		change func(*session.ProviderChange)
		want   error
	}{
		"another URL": {
			func(c *session.ProviderChange) { c.Directory = directoryChange(t, `{"url":"`+other+`"}`) }, session.ErrDirectoryURLFixed,
		},
		"another subject": {
			func(c *session.ProviderChange) { c.Directory = directoryChange(t, `{"subject":"entryUUID"}`) }, session.ErrDirectorySubjectFixed,
		},
		"client secret": {func(c *session.ProviderChange) { c.ClientSecret = &value }, session.ErrInvalidProvider},
		"a refusal of the installation": {
			func(c *session.ProviderChange) {
				c.Directory, refuse = directoryChange(t, `{"userFilter":"(uid={user})"}`), errCheck
			}, errCheck,
		},
		"an unknown setting": {
			func(c *session.ProviderChange) { c.Directory = []byte(`{"skipTLS":true}`) }, session.ErrInvalidProvider,
		},
	} {
		c := emptyDirectoryChange(1)
		tc.change(&c)

		if _, _, err := f.admin.Update(ctx, sessionCallerEntry(), "corp", c, allowReach); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}

		refuse = nil
	}

	got, err := f.admin.Get(ctx, "corp")
	if err != nil || got.Version != 1 || got.Binding().DirectoryURL != directoryURL {
		t.Errorf("provider = %+v, %v; want no change", got, err)
	}

	// A disable works also when the installation refuses the directory now.
	refuse = errCheck
	off, c := false, emptyDirectoryChange(1)
	c.Enabled, c.Directory = &off, nil

	_, _, err = f.admin.Update(ctx, sessionCallerEntry(), "corp", c, allowReach)
	if err != nil {
		t.Errorf("disable: %v", err)
	}

	none := newAdminFixture(t)
	_, createErr := none.admin.Create(
		ctx,
		sessionCallerEntry(),
		directoryInput("corp", directoryURL),
		allowReach,
	)
	if !errors.Is(createErr, session.ErrInvalidProvider) {
		t.Errorf("create on a server with no check = %v, want ErrInvalidProvider", createErr)
	}
}

// TestLDAPProviderAudit proves that the audit entry of a change names the setting
// with its old and its new value, and that no entry holds the certificates.
func TestLDAPProviderAudit(t *testing.T) {
	t.Parallel()

	f := newAdminFixtureWith(t, func(context.Context, session.ProviderConfig) error { return nil })
	_, err := f.admin.Create(
		t.Context(),
		sessionCallerEntry(),
		directoryInput("corp", directoryURL),
		allowReach,
	)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	const filter = "(uid={user})"

	c := emptyDirectoryChange(1)
	c.Directory = directoryChange(t, `{"userFilter":"`+filter+`","caBundle":"other certificates"}`)

	_, _, err = f.admin.Update(t.Context(), sessionCallerEntry(), "corp", c, allowReach)
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	made, changed := changeKeys(f.store.entries[0]), changeKeys(f.store.entries[1])
	if made["ldap.url"].New != directoryURL || made["ldap.bindPasswordRef"].New != "env:BIND" ||
		made["ldap.disabledValues"].New != `["a b" "c"]` {
		t.Errorf("entry of the create = %+v, want each setting", made)
	}

	checkChangedKeys(t, changed, filter)
}

// checkChangedKeys checks the entry of a change of the filter to filter and of the
// certificates.
func checkChangedKeys(t *testing.T, changed map[string]audit.Change, filter string) {
	t.Helper()

	if got := changed["ldap.userFilter"]; got.New != filter || got.Old == nil || *got.Old != "(sAMAccountName={user})" {
		t.Errorf("entry of the change = %+v, want the old and the new filter", changed)
	}

	if got := changed["ldap.caBundle"]; !strings.HasPrefix(got.New, "bundle sha256:") || got.Old == nil ||
		*got.Old == got.New {
		t.Errorf("entry of the change = %+v, want two digests of the certificates", changed)
	}

	if _, named := changed["ldap.url"]; named {
		t.Error("the entry of the change names a setting that did not change")
	}
}

// emptyDirectoryChange returns a change of version with no field set.
func emptyDirectoryChange(version int64) session.ProviderChange {
	return session.ProviderChange{
		Mode:         nil,
		Issuer:       nil,
		DisplayName:  nil,
		ClientID:     nil,
		ClientSecret: nil,
		Scopes:       nil,
		OAuth: session.OAuthChange{
			AuthorizationURL: nil, TokenURL: nil, UserinfoURL: nil, NameClaim: nil,
			UsernameClaim: nil, EmailClaim: nil,
		},
		Directory:            []byte(`{}`),
		AutoCreate:           nil,
		Enabled:              nil,
		Version:              version,
		CASServerURL:         nil,
		CASSubjectAttribute:  nil,
		HeaderPreset:         nil,
		HeaderName:           nil,
		HeaderIssuer:         nil,
		HeaderAudience:       nil,
		HeaderKeyURL:         nil,
		HeaderSignerARN:      nil,
		HeaderClientID:       nil,
		HeaderTrustedProxies: nil,
	}
}

// editDirectory returns the settings of doc after change.
func editDirectory(t *testing.T, doc json.RawMessage, change func(*directoryconf.Settings)) json.RawMessage {
	t.Helper()

	s, err := directoryconf.Parse(doc)
	if err != nil {
		t.Fatalf("parse the settings: %v", err)
	}

	change(s)

	out, err := s.Document()
	if err != nil {
		t.Fatalf("encode the settings: %v", err)
	}

	return out
}

// directoryChange returns doc, which must be a valid change.
func directoryChange(t *testing.T, doc string) json.RawMessage {
	t.Helper()

	if _, err := directoryconf.ParseChange(json.RawMessage(doc)); err != nil {
		t.Fatalf("change %s: %v", doc, err)
	}

	return json.RawMessage(doc)
}

// pemOf returns a bundle with one certificate block for each text.
func pemOf(texts ...string) string {
	var out strings.Builder

	for _, text := range texts {
		out.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: []byte(text)}))
	}

	return out.String()
}

// fingerprint returns the recorded fingerprint of the certificate text.
func fingerprint(text string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(text))) }

// newTrustChange creates the provider corp and returns a function that applies the
// change doc to its version, and returns the recorded changes.
func newTrustChange(t *testing.T) func(version int64, doc string) map[string]audit.Change {
	t.Helper()

	f := newAdminFixtureWith(t, func(context.Context, session.ProviderConfig) error { return nil })
	if _, err := f.admin.Create(t.Context(), sessionCallerEntry(), directoryInput("corp"), allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	return func(version int64, doc string) map[string]audit.Change {
		c := emptyDirectoryChange(version)
		c.Directory = directoryChange(t, doc)

		if _, _, err := f.admin.Update(t.Context(), sessionCallerEntry(), "corp", c, allowReach); err != nil {
			t.Fatalf("update: %v", err)
		}

		return changeKeys(f.store.entries[version])
	}
}

// sortedFingerprints returns the sorted fingerprints of the certificates texts.
func sortedFingerprints(texts ...string) []string {
	out := make([]string, 0, len(texts))
	for _, text := range texts {
		out = append(out, fingerprint(text))
	}

	slices.Sort(out)

	return out
}

// wantRecorded checks that c goes from the value old to the value v.
func wantRecorded(t *testing.T, c audit.Change, old, v string) {
	t.Helper()

	if c.New != v || c.Old == nil || *c.Old != old {
		t.Errorf("recorded change = %+v, want %q to %q", c, old, v)
	}
}

// TestDirectoryTrustAudit proves that the entry of a change of the certificate
// authority names the old and the new fingerprint of each certificate, sorted and
// with a limit, and that the entry of a change of startTLS names the two values.
func TestDirectoryTrustAudit(t *testing.T) {
	t.Parallel()

	change := newTrustChange(t)
	many := strings.Split("0123456789", "")
	version, old := int64(1), "bundle "+fingerprint("certificates of the directory")

	for _, step := range []struct{ bundle, want string }{
		{pemOf("one"), fingerprint("one")},
		{pemOf("two", "one"), strings.Join(sortedFingerprints("one", "two"), " ")},
		{
			pemOf(many...),
			strings.Join(sortedFingerprints(many...)[:8], " ") + " and 2 more, bundle " + fingerprint(pemOf(many...)),
		},
		{"", "system roots"},
	} {
		doc, err := json.Marshal(map[string]string{"caBundle": step.bundle})
		if err != nil {
			t.Fatalf("encode the change: %v", err)
		}

		wantRecorded(t, change(version, string(doc))["ldap.caBundle"], old, step.want)

		old = step.want
		version++
	}

	wantRecorded(t, change(version, `{"startTLS":false}`)["ldap.startTLS"], "true", "false")
}

func TestCheckCurrentLostBinding(t *testing.T) {
	t.Parallel()
	for _, mode := range []session.ProviderMode{session.ModeLDAP, session.ModeOIDC} {
		p := sessiontest.NewDirectoryConfig("corp", "ldaps://dir.example.org")
		if mode == session.ModeOIDC {
			p.Mode, p.Issuer, p.Directory = mode, "https://id.example.org", nil
		}
		err := p.CheckCurrent("", p.Version, true)
		if err == nil || !errors.Is(err, session.ErrBindingLost) || !strings.Contains(err.Error(), p.ID) ||
			strings.Contains(err.Error(), "LDAP flags") {
			t.Errorf("%s: %v, want a lost binding with the stored provider ID", mode, err)
		}
	}
}
