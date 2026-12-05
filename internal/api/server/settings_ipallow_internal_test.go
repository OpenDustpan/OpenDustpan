package server

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

var errLockoutStoreDown = errors.New("the settings store is down")

// lockoutStore is a setting.Store that gives fixed database values, or fails.
// It has no Update: a call of it fails the test with a nil pointer, which
// shows that the check wrote.
type lockoutStore struct {
	setting.Store

	values map[string]string
	err    error
}

// Load implements setting.Store.
func (s lockoutStore) Load(context.Context, setting.Scope) (setting.Stored, error) {
	return setting.Stored{Values: s.values, Revision: 1, Digest: ""}, s.err
}

// lockoutHandler returns a handler with only the settings service, so that the
// check of the lockout is the only layer that a patch reaches. It skips the
// route, the check of each value and the write.
func lockoutHandler(t *testing.T, store setting.Store, static setting.Static) *Handler {
	t.Helper()

	reg, err := setting.NewRegistry(ipallow.SettingDeclarations())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	h := new(Handler)
	h.settings = setting.NewService(store, reg, static, nil, nil)

	return h
}

// TestCheckIPAllowlistLockoutFailsClosed sends hostile states directly to the
// check, as if the check of each value and the write did not exist. Each state
// is a lockout or one that the check cannot judge, and each answer is a
// refusal.
func TestCheckIPAllowlistLockoutFailsClosed(t *testing.T) {
	t.Parallel()

	lockedOn := settingtest.StaticMap{ipallow.SettingEnabled: {
		Source: setting.SourceFlag, Value: "true", By: "WithIPAllowlists",
	}}
	caller := netip.MustParseAddr("198.51.100.7")

	tests := []struct {
		name   string
		store  lockoutStore
		static setting.Static
		patch  setting.Patch
		want   error
	}{
		{
			"the stored settings cannot be read",
			lockoutStore{values: nil, err: errLockoutStoreDown},
			nil,
			setting.Patch{{Key: ipallow.SettingEnabled, Value: "true"}},
			nil,
		},
		{
			"a switch that is not a boolean, with an empty list",
			lockoutStore{values: nil, err: nil},
			nil,
			setting.Patch{
				{Key: ipallow.SettingEnabled, Value: "yes"},
				{Key: ipallow.SettingInstallation, Value: ""},
			},
			errIPAllowlistEmptyList,
		},
		{
			"the switch on in the database, with a patch that empties the list",
			lockoutStore{values: map[string]string{ipallow.SettingEnabled: "true"}, err: nil},
			nil,
			setting.Patch{{Key: ipallow.SettingInstallation, Value: ""}},
			errIPAllowlistEmptyList,
		},
		{
			"the switch on with a list that does not decode",
			lockoutStore{values: nil, err: nil},
			nil,
			setting.Patch{
				{Key: ipallow.SettingEnabled, Value: "true"},
				{Key: ipallow.SettingInstallation, Value: "not-a-cidr"},
			},
			errIPAllowlistEmptyList,
		},
		{
			"a locked switch that a patch turns off, with an empty list",
			lockoutStore{values: nil, err: nil},
			lockedOn,
			setting.Patch{
				{Key: ipallow.SettingEnabled, Value: "false"},
				{Key: ipallow.SettingInstallation, Value: ""},
			},
			errIPAllowlistEmptyList,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := lockoutHandler(t, tt.store, tt.static)
			ctx := clientip.WithAddr(t.Context(), caller)

			err := h.checkIPAllowlistLockout(ctx, setting.InstallationScope(), tt.patch)
			if err == nil {
				t.Fatal("check = nil, want a refusal")
			}

			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("check = %v, want %v", err, tt.want)
			}

			// A read that fails is a refusal of its own, not a lockout answer.
			if tt.want == nil && isIPAllowlistLockout(err) {
				t.Fatalf("check = %v, want the error of the failed read", err)
			}
		})
	}
}
