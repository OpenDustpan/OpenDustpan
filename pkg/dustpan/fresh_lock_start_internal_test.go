package dustpan

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// TestFreshAuthLockedOffIsLogged proves that a start with the fresh
// authentication locked off writes one WARN line with the source of the lock,
// and that no other start writes it.
func TestFreshAuthLockedOffIsLogged(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		static setting.Static
		want   int
	}{
		"locked off": {settingtest.StaticMap{setting.SettingFreshAuthEnabled: settingtest.File("false")}, 1},
		"locked on":  {settingtest.StaticMap{setting.SettingFreshAuthEnabled: settingtest.File("true")}, 0},
		"no lock":    {nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			start := lockedOffStart(fixedSettingStore{}, nil)
			cfg := defaultSettings()
			cfg.settingsConfig.store, cfg.settingsConfig.static = fixedSettingStore{}, tc.static
			start.settings = newSettingService(cfg, nil)

			var logs bytes.Buffer

			srv := testServerWith(start)
			srv.logger = slog.New(slog.NewTextHandler(&logs, nil))

			if err := srv.warnFreshAuthLockedOff(t.Context()); err != nil {
				t.Fatalf("warnFreshAuthLockedOff = %v, want nil", err)
			}

			got := strings.Count(logs.String(), `level=WARN msg="fresh authentication: locked off`)
			if got != tc.want || strings.Count(logs.String(), "locked_by=") != tc.want {
				t.Errorf("log = %q, want %d WARN lines with the source", logs.String(), tc.want)
			}
		})
	}
}

// TestFreshAuthUnreadableStopsTheStart proves that a setting that the start
// cannot read stops the start.
func TestFreshAuthUnreadableStopsTheStart(t *testing.T) {
	t.Parallel()

	srv := testServerWith(lockedOffStart(unreadableSettingStore{fixedSettingStore: fixedSettingStore{}}, nil))

	if err := srv.warnFreshAuthLockedOff(t.Context()); !errors.Is(err, errLockTestDown) {
		t.Fatalf("warnFreshAuthLockedOff with an unreadable setting = %v, want errLockTestDown", err)
	}
}
