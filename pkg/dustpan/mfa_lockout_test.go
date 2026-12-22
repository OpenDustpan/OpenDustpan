package dustpan_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

const (
	mfaOn         = `{"mfa.enabled":true}`
	localSignInOn = `{"signIn.localPassword.enabled":"true"}`
	bothOn        = `{"mfa.enabled":true,"signIn.localPassword.enabled":"true"}`
	lockout       = "a local user with no second factor could not sign in"
)

// TestServerRefusesTheMFALockout proves that no order of the changes leaves
// built-in MFA on with a password sign-in that is set to "true". The server has
// no SSO provider: the rule also covers a provider that comes later.
func TestServerRefusesTheMFALockout(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ first, refused, undo string }{
		"password, then MFA": {localSignInOn, mfaOn, `{"signIn.localPassword.enabled":null}`},
		"MFA, then password": {mfaOn, localSignInOn, `{"mfa.enabled":false}`},
		"one change":         {`{"mfa.enabled":false}`, bothOn, `{"mfa.enabled":false}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newMFAServer(t)
			s.set(t, tc.first)

			ts := httptest.NewServer(s.handler)
			defer ts.Close()

			_, etag := readSettings(t, ts.URL)

			status, body := patchSettings(t, ts.URL, etag, tc.refused)
			if status != http.StatusBadRequest || !strings.Contains(body, lockout) {
				t.Errorf("PATCH = %d %s, want 400 with the reason", status, body)
			}

			if _, after := readSettings(t, ts.URL); after != etag {
				t.Errorf("the refused change moved the revision from %s to %s", etag, after)
			}

			s.set(t, tc.undo)
		})
	}
}

// lockoutStart builds and starts a server on st, with static as its static
// layer, and returns its log.
func lockoutStart(
	t *testing.T, st *sqlite.Store, static settingtest.StaticMap, extra ...dustpan.Option,
) (*dustpan.Server, string, error) {
	t.Helper()

	var log bytes.Buffer

	_, blobs, authn := requireServerPorts(t)

	opts := append(
		fullServerOptions(t, st, blobs, authn),
		dustpan.WithSettings(
			st.SettingStore(),
			localuser.SettingDeclarations(),
			static,
		),
		dustpan.WithPublicURL(localPublicURL),
		dustpan.WithLogger(slog.New(slog.NewTextHandler(&log, nil))),
		dustpan.WithIdempotencyStore(st.Idempotency(testWrapper(t))),
	)

	srv, err := dustpan.NewServer(append(opts, extra...)...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	err = srv.Start(t.Context())

	return srv, log.String(), err
}

// TestStartRefusesAStaticMFALockout starts a server whose static layer sets one
// of the two settings, next to the stored other one, and one that sets both.
func TestStartRefusesAStaticMFALockout(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		static settingtest.StaticMap
		stored string
	}{
		"static password": {settingtest.StaticMap{localuser.SettingEnabled: settingtest.File("true")}, mfaOn},
		"static MFA":      {settingtest.StaticMap{mfa.SettingEnabled: settingtest.File("true")}, localSignInOn},
		"static both": {settingtest.StaticMap{
			localuser.SettingEnabled: settingtest.File("true"), mfa.SettingEnabled: settingtest.File("true"),
		}, `{"mfa.enabled":false}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newMFAServer(t)
			s.set(t, tc.stored)

			if _, _, err := lockoutStart(t, s.st, tc.static); err == nil || !strings.Contains(err.Error(), lockout) {
				t.Errorf("Start = %v, want the refusal", err)
			}
		})
	}
}

// TestHiddenValueCountsForTheMFALockout turns MFA on while a static "false" hides
// a stored "true" of the password sign-in. A start without the static value
// would use the stored one.
func TestHiddenValueCountsForTheMFALockout(t *testing.T) {
	t.Parallel()

	s := newMFAServer(t)
	s.set(t, localSignInOn)

	static := settingtest.StaticMap{localuser.SettingEnabled: settingtest.File("false")}

	srv, _, err := lockoutStart(t, s.st, static, dustpan.WithOIDCProvider(oidcProvider("corp")))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	_, etag := readSettings(t, ts.URL)

	if status, body := patchSettings(t, ts.URL, etag, mfaOn); status != http.StatusBadRequest {
		t.Errorf("PATCH = %d %s, want 400", status, body)
	}
}

// TestStartWarnsAboutStoredSettings stores values through a server that takes
// them, as a restored backup does, and then starts a server that refuses them.
// The server starts, so that a person can change them.
func TestStartWarnsAboutStoredSettings(t *testing.T) {
	t.Parallel()

	old := newMFAServer(t, dustpan.AllowMFALockout())
	old.set(t, `{"mfa.enabled":true,"mfa.requireForAll":true,"signIn.localPassword.enabled":"true"}`)

	srv, log, err := lockoutStart(t, old.st, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	next := mfaServer{handler: srv.Handler(), st: old.st, person: old.person}
	next.set(t, `{"password.minLength":20}`)

	for want, line := range map[string]string{
		"the ignored value": "key=" + mfa.SettingRequireForAll,
		"the lockout":       lockout,
	} {
		if n := strings.Count(log, line); n != 1 {
			t.Errorf("%s: %d lines with %q, want 1:\n%s", want, n, line, log)
		}
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	body, _ := readSettings(t, ts.URL)

	for _, item := range body.Settings {
		ignored := item.Key == mfa.SettingRequireForAll
		if ignored != (item.IgnoredReason != "") {
			t.Errorf("%s: ignoredReason = %q", item.Key, item.IgnoredReason)
		}

		if ignored && (fmt.Sprint(item.Value) != "false" || item.Source != "default") {
			t.Errorf("%s = %v from %s, want false from default", item.Key, item.Value, item.Source)
		}
	}
}
