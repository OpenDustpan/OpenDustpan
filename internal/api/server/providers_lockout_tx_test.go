package server_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

// phantomProviderList is a provider store whose list also names an enabled
// provider that the store does not hold. The check of the handler then sees
// a sign-in path that the transaction of the write does not see, as when a
// concurrent change removes the last provider between the check and the
// write.
type phantomProviderList struct {
	*sqlite.Store
}

// ListProviderConfigs implements session.ProviderConfigStore.
func (s phantomProviderList) ListProviderConfigs(ctx context.Context) ([]session.ProviderConfig, error) {
	list, err := s.Store.ListProviderConfigs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}

	phantom := session.ProviderConfig{
		CreatedAt:    time.Time{},
		UpdatedAt:    time.Time{},
		ID:           "phantom",
		Mode:         session.ModeOIDC,
		Issuer:       "https://phantom.example",
		DisplayName:  "Phantom",
		ClientID:     "dustpan",
		SealedSecret: nil,
		Scopes:       nil,
		OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "",
			EmailClaim: "",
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
		Version:              1,
		AutoCreate:           false,
		Enabled:              true,
	}

	return append(list, phantom), nil
}

// newPhantomEnv returns a lockout env whose provider list names a phantom
// enabled provider.
func newPhantomEnv(t *testing.T, ids ...string) lockoutEnv {
	t.Helper()

	e := newLockoutEnvWith(t, func(st *sqlite.Store) session.ProviderConfigStore {
		return phantomProviderList{Store: st}
	}, ids...)

	return e
}

// TestSignInProviderRemovalIsCheckedInTheTransaction sends a disable of the
// last enabled provider while the password sign-in is "false", with a
// provider list that makes the check of the handler pass. The transaction of
// the store refuses the change alone: the answer is 409 with the fixed code
// and a denied entry, and the provider stays. The conformance suite of the
// stores proves the delete in the transaction; a delete of beta here stops
// first at the principals of beta.
func TestSignInProviderRemovalIsCheckedInTheTransaction(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, method, body string
	}{
		{"disable", http.MethodPatch, `{"version":1,"enabled":false}`},
		{"disable with a new name", http.MethodPatch, `{"version":1,"enabled":false,"displayName":"Beta"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newPhantomEnv(t, "beta")
			_, sess := e.signInSession(t, e.beta, "beta")
			e.setPasswordSignIn(t, "false")

			rec := e.sendWithSession(t, tt.method, sess, "/api/server/sign-in-providers/beta", tt.body)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"`+noSignInPathCode+`"`) {
				t.Fatalf("%s = %d %s, want 409 with %s", tt.name, rec.Code, rec.Body.String(), noSignInPathCode)
			}

			wantDenied(t, e.store, noSignInPathCode)

			if !e.providerEnabled(t, "beta") {
				t.Fatal("the refused change disabled beta")
			}
		})
	}
}

// TestSettingsPatchPasswordSignInOffIsCheckedInTheTransaction sends a change
// of the password sign-in to "false" next to a disabled provider, with a
// provider list that makes the check of the handler pass. The guard of the
// settings transaction refuses the change alone: the answer is 400 with the
// fixed code and a denied entry, and nothing changes.
func TestSettingsPatchPasswordSignInOffIsCheckedInTheTransaction(t *testing.T) {
	t.Parallel()

	e := newPhantomEnv(t)

	rec := e.patchPasswordSignIn(t, "false")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"`+noSignInPathCode+`"`) {
		t.Fatalf("patch = %d %s, want 400 with %s", rec.Code, rec.Body.String(), noSignInPathCode)
	}

	wantDenied(t, e.store, noSignInPathCode)

	cur, err := e.settings.Get(t.Context(), setting.InstallationScope())
	if err != nil || cur.Revision != 0 {
		t.Fatalf("revision after the refusal = %d, %v; want 0", cur.Revision, err)
	}
}
