package mfasvc

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/setting"
)

// Settings answers the effective value of an installation setting.
// *setting.Service meets it.
type Settings interface {
	// Effective returns the setting key of scope with its effective value
	// and its source.
	Effective(ctx context.Context, scope setting.Scope, key string) (setting.Item, error)
}

// SettingsPolicy is the mfa.PolicySource over the installation settings. The
// zero value has no settings and answers the strict policy with an error.
type SettingsPolicy struct {
	settings Settings
}

// NewSettingsPolicy returns the policy source over s.
func NewSettingsPolicy(s Settings) SettingsPolicy {
	return SettingsPolicy{settings: s}
}

// Policy implements mfa.PolicySource. It fails closed: an error of a read and
// a value that is not valid give mfa.StrictPolicy with the error.
func (p SettingsPolicy) Policy(ctx context.Context) (mfa.Policy, error) {
	if p.settings == nil {
		return mfa.StrictPolicy(), fmt.Errorf("%w: no settings for the MFA policy", mfa.ErrUnavailable)
	}

	keys := [...]string{mfa.SettingEnabled, mfa.SettingRequireForAll, mfa.SettingEnrollmentGraceDays}

	var text [len(keys)]string

	for i, key := range keys {
		item, err := p.settings.Effective(ctx, setting.InstallationScope(), key)
		if err != nil {
			return mfa.StrictPolicy(), fmt.Errorf("%w: read the setting %s: %w", mfa.ErrUnavailable, key, err)
		}

		text[i] = item.Value
	}

	return mfa.ParsePolicy(text[0], text[1], text[2])
}

// SignInFacts are the facts about a password sign-in that decide whether it
// needs a second factor.
type SignInFacts struct {
	// HasFactor reports that the person has a passkey or a TOTP factor.
	HasFactor bool
	// SSOProviderExists reports that the installation has an SSO provider.
	SSOProviderExists bool
	// LocalPasswordSet reports that the password sign-in of local users is
	// set to on.
	LocalPasswordSet bool
}

// NeedsSecondFactor reports whether a correct password makes a pending
// sign-in and no session under the policy p. While built-in MFA is on, it does
// when the person has a factor, when the policy requires a factor for all, or
// when an SSO provider exists next to the password sign-in.
func NeedsSecondFactor(p mfa.Policy, f SignInFacts) bool {
	if !p.Enabled {
		return false
	}

	return f.HasFactor || p.RequireForAll || (f.SSOProviderExists && f.LocalPasswordSet)
}
