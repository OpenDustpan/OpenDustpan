package mfasvc_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/setting"
)

var errSettings = errors.New("settings are down")

// mapSettings answers the settings of a map. A missing key is an error.
type mapSettings map[string]string

func (m mapSettings) Effective(_ context.Context, _ setting.Scope, key string) (setting.Item, error) {
	var item setting.Item

	v, ok := m[key]
	if !ok {
		return item, errSettings
	}

	item.Key, item.Value = key, v

	return item, nil
}

func TestSettingsPolicyFailsClosed(t *testing.T) {
	t.Parallel()

	good := mapSettings{
		mfa.SettingEnabled: "true", mfa.SettingRequireForAll: "false", mfa.SettingEnrollmentGraceDays: "3",
	}

	got, err := mfasvc.NewSettingsPolicy(good).Policy(t.Context())
	if err != nil || !got.Enabled || got.RequireForAll || got.EnrollmentGraceDays != 3 {
		t.Fatalf("policy = %+v, %v", got, err)
	}

	for name, s := range map[string]mfasvc.Settings{
		"no settings": nil,
		"read error":  mapSettings{mfa.SettingEnabled: "false"},
		"bad value": mapSettings{
			mfa.SettingEnabled: "off", mfa.SettingRequireForAll: "false", mfa.SettingEnrollmentGraceDays: "0",
		},
	} {
		p, policyErr := mfasvc.NewSettingsPolicy(s).Policy(t.Context())
		if policyErr == nil || !p.Enabled || !p.RequireForAll {
			t.Errorf("%s: policy = %+v, %v; want the strict policy with an error", name, p, policyErr)
		}
	}
}

func TestNeedsSecondFactor(t *testing.T) {
	t.Parallel()

	type facts = mfasvc.SignInFacts

	for name, tc := range map[string]struct {
		facts           facts
		enabled, forAll bool
		want            bool
	}{
		"MFA off":                         {facts{true, true, true}, false, true, false},
		"a factor":                        {facts{true, false, false}, true, false, true},
		"required for all":                {facts{false, false, false}, true, true, true},
		"SSO next to the password":        {facts{false, true, true}, true, false, true},
		"SSO, the password is not set on": {facts{false, true, false}, true, false, false},
		"no factor and not required":      {facts{false, false, true}, true, false, false},
	} {
		p := mfa.DefaultPolicy()
		p.Enabled, p.RequireForAll = tc.enabled, tc.forAll

		if got := mfasvc.NeedsSecondFactor(p, tc.facts); got != tc.want {
			t.Errorf("%s: NeedsSecondFactor = %t, want %t", name, got, tc.want)
		}
	}
}
