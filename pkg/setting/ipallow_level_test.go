package setting_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/setting"
)

// TestParsePatchRefusesTheSwitchAtTheNamespaceLevel sends the installation
// switch in a namespace patch to ParsePatch alone. The key has only an
// installation declaration, so each body returns ErrUnknownKey. It fails when
// ParsePatch falls back to the installation level.
func TestParsePatchRefusesTheSwitchAtTheNamespaceLevel(t *testing.T) {
	t.Parallel()

	reg, err := setting.NewRegistry(ipallow.SettingDeclarations())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	for _, body := range []string{
		`{"ipAllowlist.enabled":false}`,
		`{"ipAllowlist.enabled":true}`,
		`{"ipAllowlist.enabled":null}`,
		`{"ipAllowlist.installation":"192.0.2.0/24"}`,
	} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()

			patch, err := setting.ParsePatch([]byte(body), reg, setting.LevelNamespace)
			if !errors.Is(err, setting.ErrUnknownKey) || patch != nil {
				t.Fatalf("ParsePatch = %v, %v, want ErrUnknownKey", patch, err)
			}
		})
	}
}

// TestServicePatchRefusesTheSwitchAtTheNamespaceLevel sends the installation
// switch to the service at a namespace scope and skips ParsePatch, as if
// ParsePatch failed. Each edit returns ErrUnknownKey, the revision stays and
// the store writes no entry. It fails when the change falls back to the
// installation level.
func TestServicePatchRefusesTheSwitchAtTheNamespaceLevel(t *testing.T) {
	t.Parallel()

	reg, err := setting.NewRegistry(ipallow.SettingDeclarations())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	edits := []setting.Edit{
		{Key: ipallow.SettingEnabled, Value: "false", Delete: false},
		{Key: ipallow.SettingEnabled, Value: "true", Delete: false},
		{Key: ipallow.SettingEnabled, Value: "", Delete: true},
	}

	for _, edit := range edits {
		t.Run(edit.Value, func(t *testing.T) {
			t.Parallel()
			refuseNamespaceSwitch(t, reg, edit)
		})
	}
}

// refuseNamespaceSwitch sends edit to a new service at a namespace scope. It
// wants ErrUnknownKey, revision 0, no value and no entry.
func refuseNamespaceSwitch(t *testing.T, reg *setting.Registry, edit setting.Edit) {
	t.Helper()

	m := newMemStore()
	m.failover["acme"] = 1
	now := func() time.Time { return time.UnixMilli(1_700_000_000_123) }
	svc := setting.NewService(m, reg, nil, fakeNamespaces{failover: m.failover}, now)
	scope := setting.NamespaceScope("acme")

	_, err := svc.Patch(t.Context(), scope, setting.Patch{edit}, request("acme"))
	if !errors.Is(err, setting.ErrUnknownKey) {
		t.Fatalf("Patch of %+v = %v, want ErrUnknownKey", edit, err)
	}

	stored, err := m.Load(t.Context(), scope)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if stored.Revision != 0 || len(stored.Values) != 0 {
		t.Fatalf("namespace settings = %+v, want revision 0 and no value", stored)
	}

	if len(m.entries["acme"]) != 0 || len(m.entries[audit.ServerScope]) != 0 {
		t.Fatalf("entries = %v, want none", m.entries)
	}
}
