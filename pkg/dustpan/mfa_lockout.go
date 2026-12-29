package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/setting"
)

// mfaLockoutReason says why built-in MFA and a password sign-in that is set to
// "true" cannot be on together.
const mfaLockoutReason = "with " + mfa.SettingEnabled + " on, " + localuser.SettingEnabled +
	" cannot be \"true\" in this version: next to an SSO provider, a local user with no second factor could not " +
	"sign in. Delete the value of " + localuser.SettingEnabled + " (send null), or set " + mfa.SettingEnabled + " to false"

// textTrue is the text form of true of a setting.
const textTrue = "true"

// errMFALockoutStart refuses a start: built-in MFA is on, the password sign-in
// is set to "true", and the static layer sets at least one of the two.
var errMFALockoutStart = errors.New(mfaLockoutReason + ", then start the server again")

// mfaLockoutGuard refuses a change of the installation settings that leaves
// built-in MFA on with a password sign-in that is set to "true".
//
// Next to an SSO provider, each password needs a second factor, and a person
// with no factor cannot enroll one at the sign-in in this version. With no value
// of its own, the password sign-in is off next to an SSO provider, so only the
// value "true" can lock a person out. The rule reads no provider: it holds also
// for a provider that comes later.
type mfaLockoutGuard struct{ allowed bool }

var _ setting.Guard = mfaLockoutGuard{allowed: false}

// CheckChange implements setting.Guard. A write that changes no setting gives no
// item, and then the rule has nothing to check. A value of the database counts
// also when a static value hides it: a later start without the static value
// would use it. When the database held the two values before the change, for
// example after a restore, the change does not make the lockout, so the rule
// does not stop it: a person can still change each other setting.
func (g mfaLockoutGuard) CheckChange(
	ctx context.Context, tx setting.Tx, scope setting.Scope, after setting.Resource,
) error {
	if g.allowed || !scope.IsInstallation() ||
		!canBeOn(itemOf(after, mfa.SettingEnabled)) || !canBeOn(itemOf(after, localuser.SettingEnabled)) {
		return nil
	}

	before, err := tx.Load(ctx, scope)
	if err != nil {
		return fmt.Errorf("read the settings before the change: %w", err)
	}

	if before.Values[mfa.SettingEnabled] == textTrue && before.Values[localuser.SettingEnabled] == textTrue {
		return nil
	}

	return &setting.KeyError{
		Err: setting.ErrInvalidValue, Key: localuser.SettingEnabled, Reason: mfaLockoutReason, Source: "", By: "",
	}
}

// canBeOn reports whether item is "true" now, or would be without its static
// value.
func canBeOn(item setting.Item) bool { return item.Value == textTrue || item.DatabaseValue == textTrue }

// mfaLockout reports whether res has built-in MFA on and the password sign-in
// set to "true".
func mfaLockout(res setting.Resource) bool {
	return itemOf(res, mfa.SettingEnabled).Value == textTrue && itemOf(res, localuser.SettingEnabled).Value == textTrue
}

// itemOf returns the item of key in res, or the zero Item.
func itemOf(res setting.Resource, key string) setting.Item {
	for i := range res.Items {
		if res.Items[i].Key == key {
			return res.Items[i]
		}
	}

	var none setting.Item

	return none
}

// storedSettingsStart is what the start needs to check the stored settings.
type storedSettingsStart struct {
	// settings is nil when the server keeps no settings.
	settings *setting.Service
	// lockoutAllowed is true only in a test that drives the gate.
	lockoutAllowed bool
}

// newStoredSettingsStart returns what the start needs to check the stored
// settings of cfg.
func newStoredSettingsStart(cfg *settings) storedSettingsStart {
	return storedSettingsStart{settings: newSettingService(cfg, nil), lockoutAllowed: cfg.mfaLockoutAllowed}
}

// checkStoredSettings reads the installation settings at the start. It logs a
// warning for each stored value that the server does not read, and applies the
// rule of mfaLockoutGuard to a static value, which no change checks.
//
// A static value that would lock people out stops the start: the operator can
// delete it. Two stored values, for example of another version, only give a
// warning: a server that does not start could not take the change back.
func (s *Server) checkStoredSettings(ctx context.Context) error {
	if s.storedSettings.settings == nil {
		return nil
	}

	res, err := s.storedSettings.settings.Get(ctx, setting.InstallationScope())
	if err != nil {
		return fmt.Errorf("read the installation settings at the start: %w", err)
	}

	for i := range res.Items {
		if reason := res.Items[i].Ignored; reason != "" {
			s.logger.WarnContext(ctx, "the server does not read the stored value of a setting",
				slog.String("key", res.Items[i].Key), slog.String("reason", reason))
		}
	}

	// A process with no api component serves no sign-in.
	if s.storedSettings.lockoutAllowed || !s.signInPath.api || !mfaLockout(res) {
		return nil
	}

	if itemOf(res, localuser.SettingEnabled).Source != setting.SourceDatabase ||
		itemOf(res, mfa.SettingEnabled).Source != setting.SourceDatabase {
		return errMFALockoutStart
	}

	s.logger.WarnContext(ctx, "a local user with no second factor cannot sign in next to an SSO provider",
		slog.String("reason", mfaLockoutReason))

	return nil
}
