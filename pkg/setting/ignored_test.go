package setting_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// errTooLarge is the refusal of the check of the test.
var errTooLarge = errors.New("9 is too large")

// TestReadShowsAnIgnoredStoredValue reads stored values that the server does not
// use. Each one shows the default and the reason.
func TestReadShowsAnIgnoredStoredValue(t *testing.T) {
	t.Parallel()

	limit := validDecl()
	limit.Check = func(value string) error {
		if value == "9" {
			return errTooLarge
		}

		return nil
	}

	staticOnly := limit
	staticOnly.Database = false

	secret := staticOnly
	secret.Secret = true

	file := settingtest.StaticMap{limit.Key: settingtest.File("3")}

	for name, tc := range map[string]struct {
		static        settingtest.StaticMap
		stored        string
		value, reason string
		decl          setting.Declaration
	}{
		"used":               {nil, "2", "2", "", limit},
		"refused by a check": {nil, "9", "1", "9 is too large", limit},
		"not of the kind":    {nil, "x", "1", "the value is not a whole number", limit},
		"under a static":     {file, "9", "3", "9 is too large", limit},
		"secret":             {nil, "9", "", "only the static layer can set this key", secret},
		"no database layer":  {nil, "2", "1", "only the static layer can set this key", staticOnly},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			reg, err := setting.NewRegistry([]setting.Declaration{tc.decl})
			if err != nil {
				t.Fatalf("NewRegistry: %v", err)
			}

			res := setting.Read(reg, setting.InstallationScope(), tc.static, setting.Stored{
				Values: map[string]string{tc.decl.Key: tc.stored}, Revision: 1, Digest: "",
			})

			if it := res.Items[0]; it.Value != tc.value || it.Ignored != tc.reason {
				t.Errorf("value %q, ignored %q, want %q and %q", it.Value, it.Ignored, tc.value, tc.reason)
			}
		})
	}
}
