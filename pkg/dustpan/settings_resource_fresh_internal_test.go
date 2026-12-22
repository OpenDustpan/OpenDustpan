package dustpan

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/setting"
)

// TestSettingDeclarationsHoldFreshAuthEnabledOnce proves that the settings
// resource declares freshAuthEnabled one time, for a caller that gives the
// declaration, as the command does, and for a caller that gives none.
func TestSettingDeclarationsHoldFreshAuthEnabledOnce(t *testing.T) {
	t.Parallel()

	// A declaration of the caller with no security rule must not replace the one
	// of the server.
	weak := setting.FreshAuthEnabledDeclaration()
	weak.ReducesSecurity = nil

	for name, given := range map[string][]setting.Declaration{
		"given":     {setting.FreshAuthEnabledDeclaration()},
		"not given": nil,
		"weaker":    {weak},
	} {
		cfg := defaultSettings()
		cfg.settingsConfig.declarations = given

		decls := settingDeclarations(cfg)

		if _, err := setting.NewRegistry(decls); err != nil {
			t.Fatalf("%s: registry: %v", name, err)
		}

		count := 0

		for i := range decls {
			if decls[i].Key == setting.SettingFreshAuthEnabled {
				count++

				if decls[i].ReducesSecurity == nil {
					t.Errorf("%s: freshAuthEnabled has no security rule", name)
				}
			}
		}

		if count != 1 {
			t.Errorf("%s: declarations of freshAuthEnabled = %d, want 1", name, count)
		}
	}
}
