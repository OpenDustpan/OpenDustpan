package dustpan_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/triggerlimit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

func TestTriggerLimitSettings(t *testing.T) {
	t.Parallel()

	ts := startSettingsServer(t, dustpan.DefaultDrainPeriod)
	doc, etag := readSettings(t, ts.URL)
	for key, want := range map[string]float64{"triggers.maxPerUnit": 20, "triggers.maxFollowersPerSource": 50} {
		item := itemOf(t, doc, key)
		if item.Value != want || item.Source != "default" || !item.DatabaseLayer || item.Locked ||
			item.Apply != "live" {
			t.Errorf("%s = %+v, want live database setting with default %v", key, item, want)
		}

		checkBadTriggerLimits(t, ts.URL, etag, key)
	}

	status, body := patchSettings(t, ts.URL, etag, `{"triggers.maxPerUnit":1,"triggers.maxFollowersPerSource":64}`)
	if status != http.StatusOK {
		t.Fatalf("PATCH limits = %d %s, want 200", status, body)
	}
	after, _ := readSettings(t, ts.URL)
	for key, want := range map[string]float64{triggerlimit.UnitKey: 1, triggerlimit.SourceKey: 64} {
		if got := itemOf(t, after, key); got.Source != "database" || got.Value != want {
			t.Errorf("%s = %+v, want stored value %v", key, got, want)
		}
	}
}

func TestTriggerLimitSettingsRefuseStaticOverrides(t *testing.T) {
	t.Parallel()
	for _, key := range []string{triggerlimit.UnitKey, triggerlimit.SourceKey, principal.SettingFullSync} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			p := newPorts(t)
			static := settingtest.StaticMap{key: settingtest.File("42")}
			opts := append(
				fullServerOptions(t, p.st, p.blobs, p.authn),
				dustpan.WithSettings(p.st.SettingStore(), nil, static),
			)
			_, err := dustpan.NewServer(opts...)
			if !errors.Is(err, dustpan.ErrInvalidOption) ||
				!strings.Contains(err.Error(), key) {
				t.Fatalf("NewServer = %v, want ErrInvalidOption naming %s", err, key)
			}
		})
	}
}

func checkBadTriggerLimits(t *testing.T, base, etag, key string) {
	t.Helper()
	for _, value := range []string{"0", "-1", "1.5"} {
		status, body := patchSettings(t, base, etag, `{"`+key+`":`+value+`}`)
		if status != http.StatusBadRequest {
			t.Fatalf("PATCH %s to %s = %d %s, want 400", key, value, status, body)
		}
	}
}
