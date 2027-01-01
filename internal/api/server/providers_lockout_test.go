package server_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

const (
	noSignInPathCode = "local-user.no-sign-in-path"
	unavailableCode  = "local-user.unavailable"
)

// errProviderList is the failure of failingProviderList.
var errProviderList = errors.New("provider list failed")

// failingProviderList is a provider store whose list fails while fail is set.
type failingProviderList struct {
	*sqlite.Store

	fail *atomic.Bool
}

// ListProviderConfigs implements session.ProviderConfigStore.
func (s failingProviderList) ListProviderConfigs(ctx context.Context) ([]session.ProviderConfig, error) {
	if s.fail.Load() {
		return nil, errProviderList
	}

	list, err := s.Store.ListProviderConfigs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}

	return list, nil
}

// failingSettingsRead is a settings store whose load fails while fail is set.
type failingSettingsRead struct {
	setting.Store

	fail *atomic.Bool
}

// Load implements setting.Store.
func (s failingSettingsRead) Load(ctx context.Context, scope setting.Scope) (setting.Stored, error) {
	if s.fail.Load() {
		return setting.Stored{Values: nil, Revision: 0, Digest: ""}, errSettingsRead
	}

	stored, err := s.Store.Load(ctx, scope)
	if err != nil {
		return setting.Stored{Values: nil, Revision: 0, Digest: ""}, fmt.Errorf("load: %w", err)
	}

	return stored, nil
}

// lockoutEntry returns the audit entry of a change that a test makes
// straight in a service.
func lockoutEntry(at time.Time) audit.Entry {
	return audit.Entry{
		At: at, Namespace: audit.ServerScope, Subject: "test", IDPSubject: "", TokenID: "",
		Action: "server:manage-sign-in", Object: "sign-in-provider:beta", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "",
		Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "",
		Origin: nil,
	}
}

// lockoutEnv is a provider env with no provider of the configuration, the
// settings of the password sign-in, and switches that make the provider list
// or the settings read fail.
type lockoutEnv struct {
	providerEnv

	failList     *atomic.Bool
	failSettings *atomic.Bool
}

// newLockoutEnv returns a lockoutEnv with the enabled stored providers ids,
// all at the test provider beta.
func newLockoutEnv(t *testing.T, ids ...string) lockoutEnv {
	t.Helper()

	failList := new(atomic.Bool)

	e := newLockoutEnvWith(t, func(st *sqlite.Store) session.ProviderConfigStore {
		return failingProviderList{Store: st, fail: failList}
	}, ids...)
	e.failList = failList

	return e
}

// newLockoutEnvWith is newLockoutEnv with the provider store that wrap
// returns.
func newLockoutEnvWith(
	t *testing.T, wrap func(st *sqlite.Store) session.ProviderConfigStore, ids ...string,
) lockoutEnv {
	t.Helper()

	failList, failSettings := new(atomic.Bool), new(atomic.Bool)

	e := newProviderEnvLockout(t, nil, wrap,
		&lockoutOptions{wrapSettings: func(s setting.Store) setting.Store {
			return failingSettingsRead{Store: s, fail: failSettings}
		}},
	)

	for _, id := range ids {
		_, err := e.admin.Create(t.Context(), lockoutEntry(e.clock.Now()), session.ProviderInput{
			ID:           id,
			Mode:         session.ModeOIDC,
			Issuer:       e.beta.Issuer(),
			DisplayName:  id,
			ClientID:     "dustpan-beta",
			ClientSecret: betaSecret,
			Scopes:       []string{"profile", "email"},
			Directory:    nil,
			OAuth: session.OAuthSettings{
				AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "",
				UsernameClaim: "", EmailClaim: "",
			},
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
			AutoCreate:           true,
			Enabled:              true,
		}, allowReach)
		if err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}

	return lockoutEnv{providerEnv: e, failList: failList, failSettings: failSettings}
}

// setPasswordSignIn sets the password sign-in setting to value, with a fresh
// step.
func (e lockoutEnv) setPasswordSignIn(t *testing.T, value string) {
	t.Helper()

	cur, err := e.settings.Get(t.Context(), setting.InstallationScope())
	if err != nil {
		t.Fatalf("read the settings: %v", err)
	}

	entry := lockoutEntry(e.clock.Now())

	_, err = e.settings.Patch(t.Context(), setting.InstallationScope(),
		setting.Patch{{Key: localuser.SettingEnabled, Value: value, Delete: false}},
		setting.PatchRequest{Entry: entry, IfMatch: cur.Revision, Fresh: setting.FreshStepPassed})
	if err != nil {
		t.Fatalf("set %s to %q: %v", localuser.SettingEnabled, value, err)
	}
}

// betaEnabled reports whether the stored provider beta is enabled.
func (e lockoutEnv) betaEnabled(t *testing.T) bool {
	t.Helper()

	p, err := e.admin.Get(t.Context(), "beta")
	if err != nil {
		t.Fatalf("get beta: %v", err)
	}

	return p.Enabled
}

// wantDenied checks that the last server entry is a denied entry with the
// reason code.
func wantDenied(t *testing.T, st *sqlite.Store, code string) {
	t.Helper()

	entries := serverEntries(t, st)
	for i := range entries {
		if entries[i].Outcome == audit.OutcomeDenied && entries[i].Reason == code {
			return
		}
	}

	t.Fatalf("entries = %+v, want an entry with the outcome denied and the reason %q", entries, code)
}

// TestSignInProviderRefusesRemovingTheLastProvider sends a disable and a
// delete of the last enabled identity provider while the password sign-in is
// set to "false", straight to the provider routes. Each answer is a 409 with
// the fixed code and a denied entry, and the provider stays.
func TestSignInProviderRefusesRemovingTheLastProvider(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, method, body string
	}{
		{"disable", http.MethodPatch, `{"version":1,"enabled":false}`},
		{"delete", http.MethodDelete, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newLockoutEnv(t, "beta")
			_, sess := e.signInSession(t, e.beta, "beta")
			e.setPasswordSignIn(t, "false")

			rec := e.sendWithSession(t, tt.method, sess, "/api/server/sign-in-providers/beta", tt.body)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"`+noSignInPathCode+`"`) {
				t.Fatalf("%s = %d %s, want 409 with %s", tt.name, rec.Code, rec.Body.String(), noSignInPathCode)
			}

			wantDenied(t, e.store, noSignInPathCode)

			if !e.betaEnabled(t) {
				t.Fatal("the refused change disabled beta")
			}
		})
	}
}

// TestSignInProviderRemovalFailsClosed makes the read of the providers or of
// the setting fail during a disable of the last provider. The change answers
// 503, writes a denied entry and leaves the provider enabled.
func TestSignInProviderRemovalFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		fail func(e lockoutEnv)
	}{
		{"provider list", func(e lockoutEnv) { e.failList.Store(true) }},
		{"settings read", func(e lockoutEnv) { e.failSettings.Store(true) }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newLockoutEnv(t, "beta")
			_, sess := e.signInSession(t, e.beta, "beta")
			e.setPasswordSignIn(t, "false")
			tt.fail(e)

			rec := e.sendWithSession(t, http.MethodPatch, sess, "/api/server/sign-in-providers/beta",
				`{"version":1,"enabled":false}`)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("disable = %d %s, want 503", rec.Code, rec.Body.String())
			}

			wantDenied(t, e.store, unavailableCode)

			e.failList.Store(false)

			if !e.betaEnabled(t) {
				t.Fatal("the refused change disabled beta")
			}
		})
	}
}

// TestSignInProviderRemovalLeavesOtherChangesAlone proves that the check
// refuses only the lock-out: a disable that leaves another provider, and a
// disable with the password sign-in not set to "false", still run.
func TestSignInProviderRemovalLeavesOtherChangesAlone(t *testing.T) {
	t.Parallel()

	e := newLockoutEnv(t, "beta", "gamma")
	_, sess := e.signInSession(t, e.beta, "beta")
	e.setPasswordSignIn(t, "false")

	const disable = `{"version":1,"enabled":false}`

	target := "/api/server/sign-in-providers/gamma"
	if rec := e.sendWithSession(t, http.MethodPatch, sess, target, disable); rec.Code != http.StatusOK {
		t.Fatalf("disable gamma next to beta = %d %s, want 200", rec.Code, rec.Body.String())
	}

	e.setPasswordSignIn(t, "true")

	target = "/api/server/sign-in-providers/beta"
	if rec := e.sendWithSession(t, http.MethodPatch, sess, target, disable); rec.Code != http.StatusOK {
		t.Fatalf("disable beta with the password sign-in on = %d %s, want 200", rec.Code, rec.Body.String())
	}
}

// TestSettingsPatchPasswordSignInOffFailsClosed makes the list of the
// providers fail during a change of the password sign-in to "false". The
// change answers 503, writes a denied entry and changes nothing.
func TestSettingsPatchPasswordSignInOffFailsClosed(t *testing.T) {
	t.Parallel()

	e := newLockoutEnv(t, "beta")
	e.failList.Store(true)

	rec := e.patchPasswordSignIn(t, "false")

	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"`+unavailableCode+`"`) {
		t.Fatalf("patch = %d %s, want 503 with %s", rec.Code, rec.Body.String(), unavailableCode)
	}

	wantDenied(t, e.store, unavailableCode)

	e.failList.Store(false)

	cur, err := e.settings.Get(t.Context(), setting.InstallationScope())
	if err != nil || cur.Revision != 0 {
		t.Fatalf("revision after the refusal = %d, %v; want 0", cur.Revision, err)
	}
}

// patchPasswordSignIn sends a settings change of the password sign-in to
// value with the access token of the administrator.
func (e lockoutEnv) patchPasswordSignIn(t *testing.T, value string) *httptest.ResponseRecorder {
	t.Helper()

	cur, err := e.settings.Get(t.Context(), setting.InstallationScope())
	if err != nil {
		t.Fatalf("read the settings: %v", err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, settingsURL,
		strings.NewReader(`{"`+localuser.SettingEnabled+`":"`+value+`"}`))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", mergePatchType)
	req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, cur.Revision))
	req.Header.Set(idempotent.Header, sessionKey())

	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	return rec
}

// TestSettingsPatchPasswordSignInOffCountsEnabledProvidersOnly proves that a
// stored provider counts as an identity provider only while it is enabled: a
// change of the password sign-in to "false" next to a disabled provider gets
// the refusal, and next to an enabled provider it runs.
func TestSettingsPatchPasswordSignInOffCountsEnabledProvidersOnly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		enabled bool
		want    int
	}{
		{"a disabled provider", false, http.StatusBadRequest},
		{"an enabled provider", true, http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newLockoutEnv(t, "beta")

			if !tt.enabled {
				disabled := false

				_, _, err := e.admin.Update(t.Context(), lockoutEntry(e.clock.Now()), "beta", session.ProviderChange{
					Mode:         nil,
					Issuer:       nil,
					DisplayName:  nil,
					ClientID:     nil,
					ClientSecret: nil,
					Scopes:       nil,
					Directory:    nil, OAuth: session.OAuthChange{
						AuthorizationURL: nil, TokenURL: nil, UserinfoURL: nil, NameClaim: nil,
						UsernameClaim: nil, EmailClaim: nil,
					},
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
					AutoCreate:           nil,
					Enabled:              &disabled,
					Version:              1,
				}, allowReach)
				if err != nil {
					t.Fatalf("disable beta: %v", err)
				}
			}

			rec := e.patchPasswordSignIn(t, "false")
			if rec.Code != tt.want {
				t.Fatalf("patch = %d %s, want %d", rec.Code, rec.Body.String(), tt.want)
			}

			if tt.want == http.StatusBadRequest && !strings.Contains(rec.Body.String(), `"`+noSignInPathCode+`"`) {
				t.Fatalf("body = %s, want %s", rec.Body.String(), noSignInPathCode)
			}
		})
	}
}
