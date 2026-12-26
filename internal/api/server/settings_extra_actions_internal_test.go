package server

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

// TestFullSyncNeedsTheSignInAction proves the extra action of full sync alone.
// The check for a site administrator refuses a caller without the action too,
// so a request cannot show the loss of this layer.
func TestFullSyncNeedsTheSignInAction(t *testing.T) {
	t.Parallel()

	got := settingExtraActions(setting.LevelInstallation)[principal.SettingFullSync]
	if got != identity.ActionServerManageSignIn {
		t.Fatalf("extra action of full sync = %q, want %q", got, identity.ActionServerManageSignIn)
	}
}
