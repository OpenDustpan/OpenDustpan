package dustpan

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/setting"
)

// TestSettingDeclarationsHoldTheRulesOfTheServer proves that the settings
// resource declares freshAuthEnabled and each setting of built-in MFA one time
// with its security rule, for a caller that gives the declarations, as the
// command does, for a caller that gives none, and for a caller that gives them
// with no security rule.
func TestSettingDeclarationsHoldTheRulesOfTheServer(t *testing.T) {
	t.Parallel()

	own := append(mfa.SettingDeclarations(), setting.FreshAuthEnabledDeclaration())

	weak := slices.Clone(own)
	for i := range weak {
		weak[i].ReducesSecurity = nil
	}

	for name, given := range map[string][]setting.Declaration{"given": own, "not given": nil, "weaker": weak} {
		cfg := defaultSettings()
		cfg.settingsConfig.declarations = given

		decls := settingDeclarations(cfg)

		if _, err := setting.NewRegistry(decls); err != nil {
			t.Fatalf("%s: registry: %v", name, err)
		}

		for i := range own {
			if n := withSecurityRule(decls, own[i].Key); n != 1 {
				t.Errorf("%s: declarations of %s with a security rule = %d, want 1", name, own[i].Key, n)
			}
		}
	}
}

// withSecurityRule counts the declarations of key that have a security rule.
func withSecurityRule(decls []setting.Declaration, key string) int {
	n := 0

	for i := range decls {
		if decls[i].Key == key && decls[i].ReducesSecurity != nil {
			n++
		}
	}

	return n
}
