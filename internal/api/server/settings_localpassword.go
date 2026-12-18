package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/setting"
)

// errNoSignInPath refuses a change that turns the password sign-in off while
// the installation has no identity provider. The text names the setting and
// the recovery step.
var errNoSignInPath = &codedError{
	status: http.StatusBadRequest, code: errcode.LocalUserNoSignInPath, args: nil,
	message: "the change turns the password sign-in off while the installation has no identity provider, so " +
		"nobody could sign in to the console: add an identity provider first, or do not set " +
		localuser.SettingEnabled + " to \"false\"",
}

// errSignInPathUnknown refuses the change when the server cannot list the
// identity providers. It fails closed: a change that it cannot check does not
// run.
var errSignInPathUnknown = &codedError{
	status: http.StatusServiceUnavailable, code: errcode.LocalUserUnavailable, args: nil,
	message: "the server cannot read the identity providers, so it cannot check that a sign-in path remains: " +
		"try again",
}

// checkLocalPasswordLockout refuses a change of the installation settings
// that leaves signIn.localPassword.enabled at "false" while the installation
// has no identity provider. An access token cannot give the fresh step that a
// change back needs, so the change could not be undone through the API. The
// change writes nothing.
//
// Defense in depth: the password sign-in route refuses a sign-in when the
// setting is off. This check stays so that no change can put the
// installation in that state. It does not rely on the route, on the fresh
// step check of the change back, or on the check of one value.
func (h *Handler) checkLocalPasswordLockout(
	ctx context.Context, scope setting.Scope, patch setting.Patch,
) error {
	if scope.Level() != setting.LevelInstallation || !patchTouches(patch, localuser.SettingEnabled) {
		return nil
	}

	current, err := h.settings.Get(ctx, scope)
	if err != nil {
		return settingsError(err)
	}

	if valueAfter(current.Items, patch, localuser.SettingEnabled) != "false" {
		return nil
	}

	has, err := h.hasIdentityProvider(ctx)
	if err != nil {
		return errSignInPathUnknown
	}

	if !has {
		return errNoSignInPath
	}

	return nil
}

// hasIdentityProvider reports whether the installation has an identity
// provider: a provider of the configuration, or an enabled stored provider.
// A handler with no sign-in state has none.
func (h *Handler) hasIdentityProvider(ctx context.Context) (bool, error) {
	if h.signIn == nil {
		return false, nil
	}

	if len(h.signIn.providers) > 0 || len(h.signIn.passwordProviders) > 0 {
		return true, nil
	}

	if h.signIn.admin == nil {
		return false, nil
	}

	stored, err := h.signIn.admin.List(ctx)
	if err != nil {
		return false, fmt.Errorf("list the sign-in providers: %w", err)
	}

	for i := range stored {
		if stored[i].Enabled {
			return true, nil
		}
	}

	return false, nil
}

// patchTouches reports whether patch edits key.
func patchTouches(patch setting.Patch, key string) bool {
	for _, edit := range patch {
		if edit.Key == key {
			return true
		}
	}

	return false
}

// isSettingsLockout reports whether err is the refusal of a change that would
// lock people out.
func isSettingsLockout(err error) bool {
	return isIPAllowlistLockout(err) || errors.Is(err, errNoSignInPath)
}
