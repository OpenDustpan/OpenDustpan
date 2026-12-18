package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// startReader is a localuser.SignInPathReader with a fixed count of enabled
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
// entry. A read error stops the start too: the check fails closed.
func TestRefuseSignInLockout(t *testing.T) {
	t.Parallel()

	off, on := "false", "true"
	static := setting.StaticValue{Source: setting.SourceFlag, Value: off, By: "--local-password-sign-in"}

	tests := []struct {
		name      string
		path      localuser.SignInPath
		reader    localuser.SignInPathReader
		want      error
		wantEntry bool
	}{
		{
			name: "static false and no provider", path: localuser.NewSignInPath(false, &off),
			reader: startReader{count: 0, err: nil}, want: errSignInPathStart, wantEntry: true,
		},
		{
			name: "static false and an enabled stored provider", path: localuser.NewSignInPath(false, &off),
			reader: startReader{count: 1, err: nil}, want: nil, wantEntry: false,
		},
		{
			name: "static false and a provider of the configuration", path: localuser.NewSignInPath(true, &off),
			reader: nil, want: nil, wantEntry: false,
		},
		{name: "static true", path: localuser.NewSignInPath(false, &on), reader: nil, want: nil, wantEntry: false},
		{
			name: "no static value", path: localuser.NewSignInPath(false, nil), reader: nil, want: nil,
			wantEntry: false,
		},
		{
			name: "a store that keeps no providers fails closed", path: localuser.NewSignInPath(false, &off),
			reader: nil, want: localuser.ErrSignInPathUnavailable, wantEntry: false,
		},
		{
			name: "a failed read fails closed", path: localuser.NewSignInPath(false, &off),
			reader: startReader{count: 1, err: errLockTestDown}, want: localuser.ErrSignInPathUnavailable,
			wantEntry: false,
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
		path: localuser.NewSignInPath(false, &off), static: setting.StaticValue{Source: "", Value: "", By: ""},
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
			path: localuser.NewSignInPath(false, &off), static: setting.StaticValue{Source: "", Value: "", By: ""},
			reader: startReader{count: 0, err: nil}, audit: store, api: true,
		})

		if err := srv.refuseSignInLockout(t.Context()); !errors.Is(err, errSignInPathStart) {
			t.Fatalf("refuseSignInLockout with audit %T = %v, want errSignInPathStart", store, err)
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
	if signInPathOf(cfg) != localuser.NewSignInPath(false, nil) {
		t.Fatalf("rule of an empty configuration = %+v", signInPathOf(cfg))
	}

	cfg.oidcProviders = append(cfg.oidcProviders, OIDCProvider{
		HTTPClient: nil, ID: "corp", DisplayName: "Corp", Issuer: "https://idp.example", ClientID: "dustpan",
		ClientSecret: "", Scopes: nil, AutoCreate: false,
	})
	if signInPathOf(cfg) != localuser.NewSignInPath(true, nil) {
		t.Fatalf("rule with an OIDC provider = %+v", signInPathOf(cfg))
	}

	off := "false"
	cfg = defaultSettings()
	cfg.settingsConfig.static = settingtest.StaticMap{localuser.SettingEnabled: settingtest.File(off)}

	if got := signInPathOf(cfg); got != localuser.NewSignInPath(false, &off) || !got.StaticOff() {
		t.Fatalf("rule with a static false = %+v", got)
	}
}
