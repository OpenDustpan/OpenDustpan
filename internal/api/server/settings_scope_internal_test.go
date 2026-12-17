package server

import (
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// onLock is a lock recorder whose static layer locks the switch on.
type onLock struct{}

func (onLock) IPAllowlistLock() IPAllowlistLock { return IPAllowlistLock{On: true, Locked: true} }

func (onLock) LockEntry(name namespace.Name) (audit.Conditional, bool) {
	return ipallow.LockEntry(true, name), true
}

// TestScopeSettingsGuards sends hostile resources straight to scopeSettings,
// as if each other layer failed. Each row names the check that it covers. A
// row fails when its check is removed, also while the other check stays.
func TestScopeSettingsGuards(t *testing.T) {
	t.Parallel()

	reg, err := setting.NewRegistry(ipallow.SettingDeclarations())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	h := new(Handler)
	h.settings = setting.NewService(nil, reg, nil, nil, nil)
	h.lockRecorder = onLock{}

	// withSwitch has the switch off in the database layer. empty has no row,
	// so the !found check cannot hide a removed namespace-only check.
	withSwitch := setting.Read(reg, setting.InstallationScope(), nil, setting.Stored{
		Values: map[string]string{ipallow.SettingEnabled: "false"}, Revision: 3, Digest: "",
	})
	empty := setting.Resource{Items: nil, Revision: 4}

	tests := []struct {
		name  string
		guard string
		obj   identity.Object
		res   setting.Resource
	}{
		{"installation object, no row", "namespace-only", identity.ServerObject(), empty},
		{"installation object, a stored row", "namespace-only", identity.ServerObject(), withSwitch},
		{"namespace object, a stored row", "!found", identity.NamespaceObject("alpha"), withSwitch},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := h.scopeSettings(tt.obj, tt.res)
			want := settingsOf(tt.res)

			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s check: answer = %+v, want the resource unchanged %+v", tt.guard, got, want)
			}
		})
	}
}
