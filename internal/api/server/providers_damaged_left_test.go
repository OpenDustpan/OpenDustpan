package server_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// damagedListStore is a provider store whose list also names a provider
// with damage, when shown is true. Each write that takes a provider answers
// refusal and changes nothing, so a test sees what the handler does alone.
type damagedListStore struct {
	*sqlite.Store

	writes   *atomic.Int32
	refusal  error
	shown    bool
	disabled bool
}

// ListProviderConfigs implements session.ProviderConfigStore.
func (s damagedListStore) ListProviderConfigs(ctx context.Context) ([]session.ProviderConfig, error) {
	list, err := s.Store.ListProviderConfigs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}

	if !s.shown || len(list) == 0 {
		return list, nil
	}

	return append(list, s.damaged(list[0])), nil
}

// GetProviderConfig also returns the damaged provider that the list shows.
func (s damagedListStore) GetProviderConfig(ctx context.Context, id string) (session.ProviderConfig, error) {
	if !s.shown || id != "old" {
		return s.Store.GetProviderConfig(ctx, id)
	}

	p, err := s.Store.GetProviderConfig(ctx, "beta")
	if err != nil {
		return session.ProviderConfig{}, fmt.Errorf("read beta: %w", err)
	}

	return s.damaged(p), nil
}

// DisableProviderConfig implements session.ProviderConfigStore.
func (s damagedListStore) DisableProviderConfig(
	context.Context, session.ProviderConfig, audit.Entry, setting.Guard,
) (bool, error) {
	s.writes.Add(1)

	return false, s.refusal
}

// UpdateProviderConfig implements session.ProviderConfigStore.
func (s damagedListStore) UpdateProviderConfig(
	context.Context, session.ProviderConfig, audit.Entry, setting.Guard,
	func(context.Context, principal.GroupReads, []string, []string) error,
) error {
	s.writes.Add(1)

	return s.refusal
}

// DeleteProviderConfig implements session.ProviderConfigStore.
func (s damagedListStore) DeleteProviderConfig(context.Context, string, audit.Entry, setting.Guard) error {
	s.writes.Add(1)

	return s.refusal
}

func (s damagedListStore) damaged(p session.ProviderConfig) session.ProviderConfig {
	p.ID, p.Enabled, p.Unreadable = "old", !s.disabled, []string{session.SettingScopes}

	return p
}

// newDamagedListEnv returns a lockout env with the provider beta over a
// damagedListStore.
func newDamagedListEnv(t *testing.T, shown bool, refusal error) (lockoutEnv, *atomic.Int32) {
	t.Helper()

	writes := new(atomic.Int32)

	return newLockoutEnvWith(t, func(st *sqlite.Store) session.ProviderConfigStore {
		return damagedListStore{Store: st, writes: writes, refusal: refusal, shown: shown, disabled: false}
	}, "beta"), writes
}

// betaPath is the route of the provider beta.
const betaPath = "/api/server/sign-in-providers/beta"

// damagedLeftRequests returns each request that takes the provider beta.
func damagedLeftRequests() map[string][2]string {
	return map[string][2]string{
		"disable":                 {http.MethodPatch, `{"version":1,"enabled":false}`},
		"disable with a new name": {http.MethodPatch, `{"version":1,"enabled":false,"displayName":"Beta"}`},
		"delete":                  {http.MethodDelete, ""},
	}
}

// wantDamagedLeft fails unless rec is the 409 of the rule with a denied entry. The
// text names the damaged provider and never the value "true".
func wantDamagedLeft(t *testing.T, e lockoutEnv, rec *httptest.ResponseRecorder) {
	t.Helper()

	body := rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, `"`+noSignInPathCode+`"`) ||
		!strings.Contains(body, "repair, disable or delete the damaged provider") || strings.Contains(body, "true") {
		t.Fatalf("answer = %d %s, want 409 with the text of the damaged provider", rec.Code, body)
	}

	wantDenied(t, e.store, noSignInPathCode)
}

// TestDamagedProviderLeftInTheHandler proves that the handler alone refuses each
// request that takes the last sound provider beside a damaged one, for each value
// of the setting of the password sign-in. The write never reaches the store.
func TestDamagedProviderLeftInTheHandler(t *testing.T) {
	t.Parallel()

	for name, request := range damagedLeftRequests() {
		for _, value := range []string{"", "true", "false"} {
			t.Run(name+" with the setting "+value, func(t *testing.T) {
				t.Parallel()

				e, writes := newDamagedListEnv(t, true, nil)
				_, sess := e.signInSession(t, e.beta, "beta")
				e.setPasswordSignIn(t, value)

				wantDamagedLeft(t, e, e.sendWithSession(t, request[0], sess, betaPath, request[1]))

				if n := writes.Load(); n != 0 {
					t.Fatalf("%d writes reached the store, want none", n)
				}
			})
		}
	}
}

// TestDamagedProviderLeftInTheStore hides the damaged provider from the handler,
// as when it is damaged after the check. The refusal of the store gives the same
// answer.
func TestDamagedProviderLeftInTheStore(t *testing.T) {
	t.Parallel()

	for name, request := range damagedLeftRequests() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e, writes := newDamagedListEnv(t, false, fmt.Errorf("store: %w", signinpath.ErrOnlyDamagedLeft))
			_, sess := e.signInSession(t, e.beta, "beta")

			wantDamagedLeft(t, e, e.sendWithSession(t, request[0], sess, betaPath, request[1]))

			if n := writes.Load(); n != 1 {
				t.Fatalf("%d writes reached the store, want 1", n)
			}
		})
	}
}

// TestDamagedProviderLeftForRecovery proves that the handler lets a temporary
// administrator disable the last sound provider beside a damaged one, and no
// other request of these.
func TestDamagedProviderLeftForRecovery(t *testing.T) {
	t.Parallel()

	e, writes := newDamagedListEnv(t, true, nil)
	token := recoveryToken(t, e)

	e.freshOn.Store(false)

	for name, request := range damagedLeftRequests() {
		if name != "disable" {
			wantDamagedLeft(t, e, e.sendWithToken(t, request[0], token, request[1]))
		}
	}

	if n := writes.Load(); n != 0 {
		t.Fatalf("%d other writes reached the store, want none", n)
	}

	rec := e.sendWithToken(t, http.MethodPatch, token, `{"version":1,"enabled":false}`)
	if rec.Code != http.StatusOK || writes.Load() != 1 {
		t.Fatalf("disable = %d %s with %d writes, want 200 with 1", rec.Code, rec.Body.String(), writes.Load())
	}
}

// TestDamagedProviderRecoveryWithPasswordOff proves that the exception for
// recovery leaves the independent password rule in force.
func TestDamagedProviderRecoveryWithPasswordOff(t *testing.T) {
	t.Parallel()

	e, writes := newDamagedListEnv(t, true, nil)
	token := recoveryToken(t, e)
	e.freshOn.Store(false)
	e.setPasswordSignIn(t, "false")

	rec := e.sendWithToken(t, http.MethodPatch, token, `{"version":1,"enabled":false}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), noSignInPathCode) || writes.Load() != 0 {
		t.Fatalf("disable = %d %s with %d writes, want 409 with none", rec.Code, rec.Body.String(), writes.Load())
	}

	wantDenied(t, e.store, noSignInPathCode)
}

// sendWithToken sends a request for the provider beta with the access token
// token.
func (e lockoutEnv) sendWithToken(t *testing.T, method, token, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, betaPath, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)

	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	return rec
}

// TestDamagedProviderItselfCanGo sends both requests for the damaged provider.
func TestDamagedProviderItselfCanGo(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		method, body string
		want         int
	}{
		{http.MethodDelete, "", http.StatusNoContent},
		{http.MethodPatch, `{"version":1,"enabled":false}`, http.StatusOK},
	} {
		t.Run(tc.method, func(t *testing.T) {
			t.Parallel()
			e, writes := newDamagedListEnv(t, true, nil)
			_, sess := e.signInSession(t, e.beta, "beta")

			rec := e.sendWithSession(t, tc.method, sess, "/api/server/sign-in-providers/old", tc.body)
			if rec.Code != tc.want || writes.Load() != 1 {
				t.Fatalf(
					"answer = %d %s with %d writes, want %d with 1",
					rec.Code,
					rec.Body.String(),
					writes.Load(),
					tc.want,
				)
			}
		})
	}
}

// TestDisabledDamagedProviderAllowsRemoval checks that an inactive damaged
// provider does not prevent the removal of the last sound one.
func TestDisabledDamagedProviderAllowsRemoval(t *testing.T) {
	t.Parallel()

	writes := new(atomic.Int32)
	e := newLockoutEnvWith(t, func(st *sqlite.Store) session.ProviderConfigStore {
		return damagedListStore{Store: st, writes: writes, refusal: nil, shown: true, disabled: true}
	}, "beta")
	_, sess := e.signInSession(t, e.beta, "beta")

	rec := e.sendWithSession(t, http.MethodDelete, sess, betaPath, "")
	if rec.Code != http.StatusNoContent || writes.Load() != 1 {
		t.Fatalf("delete = %d %s with %d writes, want 204 with 1", rec.Code, rec.Body.String(), writes.Load())
	}
}
