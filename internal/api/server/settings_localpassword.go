package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// passwordSignInOff is the value of the password sign-in setting that turns
// the password sign-in off.
const passwordSignInOff = "false"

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

	if valueAfter(current.Items, patch, localuser.SettingEnabled) != passwordSignInOff {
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
		if stored[i].CanSignIn() {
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
	return isIPAllowlistLockout(err) || errors.Is(err, errNoSignInPath) || errors.Is(err, errSignInPathUnknown) ||
		errors.Is(err, errLastAdministratorSignIn)
}

// errProviderNoSignInPath refuses a disable or a delete of the last enabled
// identity provider while the password sign-in is set to "false". The text
// names the setting and the recovery steps. It does not name the value "true":
// beside an identity provider, the server refuses each password sign-in.
var errProviderNoSignInPath = &codedError{
	status: http.StatusConflict, code: errcode.LocalUserNoSignInPath, args: nil,
	message: "the change removes the last identity provider while " + localuser.SettingEnabled +
		" is \"false\", so nobody could sign in to the console: add another identity provider first, or set " +
		localuser.SettingEnabled + " to null",
}

// errProviderOnlyDamagedLeft refuses a change that removes the last sound
// identity provider while an enabled one with damage stays. No value of the
// setting helps, so the text names none.
var errProviderOnlyDamagedLeft = &codedError{
	status: http.StatusConflict, code: errcode.LocalUserNoSignInPath, args: nil,
	message: "the change removes the last identity provider that can sign a person in, and an enabled provider with " +
		"damaged settings stays. Beside it, the password sign-in is off, so nobody could sign in with a provider or a " +
		"password: first repair, disable or delete the damaged provider, or add another identity provider",
}

// errLastAdministratorSignIn refuses a change of the ways to sign in that would
// leave the installation with no site administrator that can sign in. The text
// names the steps that make the change possible. The last one needs no passkey,
// because an installation can have no passkey routes.
var errLastAdministratorSignIn = &codedError{
	status: http.StatusConflict, code: errcode.AccessLastSiteAdministrator, args: nil,
	message: "after the change, no site administrator whose role has no end could sign in: first add a passkey to a " +
		"site administrator that is a local user, or add a break-glass account with a passkey and give it the " +
		"site-administrator role. For a new provider, you can also create it disabled, give the role to a person of " +
		"the provider, and then enable it",
}

// checkProviderRemovalLockout refuses a change that disables or deletes the
// stored provider id, the last one that can sign a person in, while the password
// sign-in is set to "false" or an enabled provider with damage stays.
// onlyDamaged is the refusal of the second rule, and nil for the disable of a
// temporary administrator, which that rule does not stop. It fails closed: when
// the server cannot read the providers or the setting, it refuses the change. The
// change writes nothing.
//
// Defense in depth: the settings change refuses to set the password sign-in
// to "false" with no identity provider, and the transaction of the store applies
// both rules again. This check stays so that the other order of the two changes
// cannot put the installation in that state. It does not rely on the settings
// check, on the store or on the fresh step of the provider change.
func (h *Handler) checkProviderRemovalLockout(ctx context.Context, id string, onlyDamaged error) error {
	if h.signIn == nil || len(h.signIn.providers) > 0 || len(h.signIn.passwordProviders) > 0 {
		return nil
	}

	if h.signIn.admin == nil {
		return errSignInPathUnknown
	}

	stored, err := h.signIn.admin.List(ctx)
	if err != nil {
		return errSignInPathUnknown
	}

	if !removesLastProvider(stored, id) {
		return nil
	}

	if onlyDamaged != nil && keepsDamagedProvider(stored, id) {
		return onlyDamaged
	}

	off, err := h.localPasswordOff(ctx)
	if err != nil {
		return errSignInPathUnknown
	}

	if off {
		return errProviderNoSignInPath
	}

	return nil
}

// removesLastProvider reports whether a disable or a delete of the stored
// provider id leaves no enabled stored provider: id is enabled, and no other
// stored provider is.
func removesLastProvider(stored []session.ProviderConfig, id string) bool {
	removes := false

	for i := range stored {
		// A provider with settings that nobody can read is no sign-in path, so it
		// does not make the removal of another one safe.
		if !stored[i].CanSignIn() {
			continue
		}

		if stored[i].ID != id {
			return false
		}

		removes = true
	}

	return removes
}

// keepsDamagedProvider reports whether an enabled stored provider other than id
// has damage.
func keepsDamagedProvider(stored []session.ProviderConfig, id string) bool {
	return slices.ContainsFunc(stored, func(p session.ProviderConfig) bool {
		return p.ID != id && p.Enabled && !p.CanSignIn()
	})
}

// recoveryDisable reports whether the change of a provider only disables it and
// caller is a temporary administrator that did not end. The transaction of the
// store checks the caller, its token and its role again. It is false when the
// server keeps no temporary administrators.
func (h *Handler) recoveryDisable(
	ctx context.Context, caller identity.Principal, req providerChangeRequest,
) (bool, error) {
	if h.tempAdmins == nil || !req.onlyDisables() {
		return false, nil
	}

	record, err := h.tempAdmins.GetTempAdminBySubject(ctx, caller.Subject)

	switch {
	case errors.Is(err, tempadmin.ErrNotFound):
		return false, nil
	case err != nil:
		return false, errSignInPathUnknown
	default:
		return record.EndedAt.IsZero() && record.ActiveAt(h.now()), nil
	}
}

// localPasswordOff reports whether the effective value of the password
// sign-in setting is "false". With no settings service, or with no
// declaration of the setting, the value is empty: the password sign-in is
// then on when the installation has no enabled identity provider. A damaged
// provider that is enabled still counts there, so next to one the password
// sign-in stays off. The ways in are then a passkey and the host command.
func (h *Handler) localPasswordOff(ctx context.Context) (bool, error) {
	if h.settings == nil {
		return false, nil
	}

	if _, ok := h.settings.Registry().Lookup(setting.LevelInstallation, localuser.SettingEnabled); !ok {
		return false, nil
	}

	item, err := h.settings.Effective(ctx, setting.InstallationScope(), localuser.SettingEnabled)
	if err != nil {
		return false, fmt.Errorf("read the setting %s: %w", localuser.SettingEnabled, err)
	}

	return item.Value == passwordSignInOff, nil
}

// providerLockoutReason returns the audit reason of the refusal of a provider
// change that would leave no sign-in path or no site administrator that can
// sign in, or that the server could not check. It returns "" for any other
// error.
func providerLockoutReason(err error) string {
	switch {
	case errors.Is(err, errProviderNoSignInPath), errors.Is(err, errProviderOnlyDamagedLeft):
		return errcode.LocalUserNoSignInPath
	case errors.Is(err, errLastAdministratorSignIn):
		return errcode.AccessLastSiteAdministrator
	case errors.Is(err, errSignInPathUnknown):
		return errcode.LocalUserUnavailable
	default:
		return ""
	}
}
