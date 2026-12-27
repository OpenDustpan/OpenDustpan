package dustpan

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// startReader is a signinpath.Reader with a fixed count of enabled
// providers.
type startReader struct {
	count int64
	err   error
}

func (startReader) PasswordSignInStored(context.Context) (string, bool, error) { return "", false, nil }

func (r startReader) CountEnabledSignInProviders(context.Context) (int64, error) {
	return r.count, r.err
}

// signInStartServer returns a server that has only what refuseSignInLockout
// uses.
func signInStartServer(start signInPathStart) *Server {
	srv := new(Server)
	srv.logger = slog.New(slog.DiscardHandler)
	srv.now = func() time.Time { return time.Unix(1, 0).UTC() }
	srv.signInPath = start

	return srv
}

// TestRefuseSignInLockout is the table of the start check of the rule of a
// sign-in path. A static "false" with no identity provider stops the start
// with an error that names the setting and the fix, and writes a denied
// entry. A read error stops the start too, with a denied entry: the check
// fails closed.
func TestRefuseSignInLockout(t *testing.T) {
	t.Parallel()

	off, on := "false", "true"
	static := setting.StaticValue{Source: setting.SourceFlag, Value: off, By: "--local-password-sign-in"}

	tests := []struct {
		name      string
		path      signinpath.Rule
		reader    signinpath.Reader
		want      error
		wantEntry bool
	}{
		{
			name: "static false and no provider", path: signinpath.New(false, &off),
			reader: startReader{count: 0, err: nil}, want: errSignInPathStart, wantEntry: true,
		},
		{
			name: "static false and an enabled stored provider", path: signinpath.New(false, &off),
			reader: startReader{count: 1, err: nil}, want: nil, wantEntry: false,
		},
		{
			name: "static false and a provider of the configuration", path: signinpath.New(true, &off),
			reader: nil, want: nil, wantEntry: false,
		},
		{name: "static true", path: signinpath.New(false, &on), reader: nil, want: nil, wantEntry: false},
		{
			name: "no static value", path: signinpath.New(false, nil), reader: nil, want: nil,
			wantEntry: false,
		},
		{
			name: "a store that keeps no providers fails closed", path: signinpath.New(false, &off),
			reader: nil, want: localuser.ErrSignInPathUnavailable, wantEntry: true,
		},
		{
			name: "a failed read fails closed", path: signinpath.New(false, &off),
			reader: startReader{count: 1, err: errLockTestDown}, want: localuser.ErrSignInPathUnavailable,
			wantEntry: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var entries []audit.Entry

			srv := signInStartServer(signInPathStart{
				path: tc.path, static: static, reader: tc.reader, audit: recordingServerAudit{entries: &entries},
				api: true,
			})

			err := srv.refuseSignInLockout(t.Context())
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("refuseSignInLockout = %v, want %v", err, tc.want)
			}

			if tc.wantEntry != (len(entries) == 1) {
				t.Fatalf("entries = %+v, want an entry: %t", entries, tc.wantEntry)
			}

			if tc.wantEntry && (entries[0].Outcome != audit.OutcomeDenied ||
				!strings.Contains(entries[0].Reason, static.By)) {
				t.Fatalf("entry = %+v, want a denied entry that names %s", entries[0], static.By)
			}
		})
	}
}

// TestRefuseSignInLockoutOnlyWithTheAPIComponent proves that a process with
// no api component starts: it serves no sign-in and reads no identity
// provider of the configuration.
func TestRefuseSignInLockoutOnlyWithTheAPIComponent(t *testing.T) {
	t.Parallel()

	off := "false"
	srv := signInStartServer(signInPathStart{
		path: signinpath.New(false, &off), static: setting.StaticValue{Source: "", Value: "", By: ""},
		reader: startReader{count: 0, err: nil}, audit: nil, api: false,
	})

	if err := srv.refuseSignInLockout(t.Context()); err != nil {
		t.Fatalf("refuseSignInLockout of a worker-only process = %v, want nil", err)
	}
}

// TestRefuseSignInLockoutDoesNotDependOnTheRecord proves that a start with no
// audit store, or with an append that fails, is still refused.
func TestRefuseSignInLockoutDoesNotDependOnTheRecord(t *testing.T) {
	t.Parallel()

	off := "false"

	for _, store := range []audit.ServerStore{nil, failingServerAudit{}} {
		srv := signInStartServer(signInPathStart{
			path: signinpath.New(false, &off), static: setting.StaticValue{Source: "", Value: "", By: ""},
			reader: startReader{count: 0, err: nil}, audit: store, api: true,
		})

		if err := srv.refuseSignInLockout(t.Context()); !errors.Is(err, errSignInPathStart) {
			t.Fatalf("refuseSignInLockout with audit %T = %v, want errSignInPathStart", store, err)
		}

		srv.signInPath.reader = startReader{count: 0, err: errLockTestDown}

		if err := srv.refuseSignInLockout(t.Context()); !errors.Is(err, localuser.ErrSignInPathUnavailable) {
			t.Fatalf("refuseSignInLockout of a failed read with audit %T = %v, want ErrSignInPathUnavailable",
				store, err)
		}
	}
}

// TestSignInPathStartErrorNamesTheSettingAndTheFix proves the text of the
// refusal of the start.
func TestSignInPathStartErrorNamesTheSettingAndTheFix(t *testing.T) {
	t.Parallel()

	text := errSignInPathStart.Error()
	for _, want := range []string{localuser.SettingEnabled, "add an identity provider", "delete the static value"} {
		if !strings.Contains(text, want) {
			t.Fatalf("start error %q does not name %q", text, want)
		}
	}
}

// TestSignInPathOf proves that the rule of the configuration counts the
// OIDC and the LDAP providers of the configuration and reads the static
// value.
func TestSignInPathOf(t *testing.T) {
	t.Parallel()

	cfg := defaultSettings()
	if signInPathOf(cfg) != signinpath.New(false, nil) {
		t.Fatalf("rule of an empty configuration = %+v", signInPathOf(cfg))
	}

	cfg.oidcProviders = append(cfg.oidcProviders, OIDCProvider{
		HTTPClient: nil, ID: "corp", DisplayName: "Corp", Issuer: "https://idp.example", ClientID: "dustpan",
		ClientSecret: "", Scopes: nil, AutoCreate: false,
	})
	if signInPathOf(cfg) != signinpath.New(true, nil) {
		t.Fatalf("rule with an OIDC provider = %+v", signInPathOf(cfg))
	}

	off := "false"
	cfg = defaultSettings()
	cfg.settingsConfig.static = settingtest.StaticMap{localuser.SettingEnabled: settingtest.File(off)}

	if got := signInPathOf(cfg); got != signinpath.New(false, &off) || !got.StaticOff() {
		t.Fatalf("rule with a static false = %+v", got)
	}
}

// factsStore is a store that keeps the sign-in facts of the configuration.
type factsStore struct {
	namespace.Store

	facts signinpath.Facts
}

// SetSignInFacts implements signInFactsSetter.
func (s *factsStore) SetSignInFacts(facts signinpath.Facts) { s.facts = facts }

// TestSetSignInFacts proves that the store gets the OIDC and the LDAP providers
// of the configuration and the static value.
func TestSetSignInFacts(t *testing.T) {
	t.Parallel()

	off := "false"
	store := &factsStore{Store: nil, facts: signinpath.NewFacts(nil, nil)}
	cfg := defaultSettings()
	cfg.namespaceStore = store
	cfg.oidcProviders = []OIDCProvider{{
		HTTPClient: nil, ID: "corp", DisplayName: "Corp", Issuer: "https://idp.example", ClientID: "dustpan",
		ClientSecret: "", Scopes: nil, AutoCreate: false,
	}}
	cfg.ldapProviders = make([]LDAPProvider, 1)
	cfg.ldapProviders[0].ID = "ldap"

	setSignInFacts(cfg)

	if want := signinpath.NewFacts([]string{"corp", "ldap"}, nil); store.facts != want {
		t.Fatalf("facts = %+v, want %+v", store.facts, want)
	}

	cfg.settingsConfig.static = settingtest.StaticMap{localuser.SettingEnabled: settingtest.File(off)}

	setSignInFacts(cfg)

	if want := signinpath.NewFacts([]string{"corp", "ldap"}, &off); store.facts != want {
		t.Fatalf("facts with a static value = %+v, want %+v", store.facts, want)
	}
}

// TestSetSignInFactsWarnsAboutAnotherStore writes a warning for a store that
// takes no facts.
func TestSetSignInFactsWarnsAboutAnotherStore(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	cfg := defaultSettings()
	cfg.namespaceStore = struct{ namespace.Store }{Store: nil}
	cfg.logger = slog.New(slog.NewTextHandler(&logs, nil))

	setSignInFacts(cfg)

	if got := logs.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "SetSignInFacts") {
		t.Fatalf("log = %q, want one warning that names the method", got)
	}
}

// TestBuiltinStoresTakeTheSignInFacts fails when a built-in store no longer
// takes the facts: the server would then set nothing.
func TestBuiltinStoresTakeTheSignInFacts(t *testing.T) {
	t.Parallel()

	for _, store := range []any{(*sqlite.Store)(nil), (*postgres.Store)(nil)} {
		if _, ok := store.(signInFactsSetter); !ok {
			t.Errorf("%T does not take the sign-in facts", store)
		}
	}
}
