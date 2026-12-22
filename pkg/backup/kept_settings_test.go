package backup_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestEachRestoreKeepsTheFullSyncSetting proves that full sync is a setting
// that no restore changes, and that no swap decision names it: a decision that
// left it out would let a backup turn full sync on.
func TestEachRestoreKeepsTheFullSyncSetting(t *testing.T) {
	t.Parallel()

	if !slices.Contains(backup.AlwaysKeptSettingKeys(), principal.SettingFullSync) {
		t.Fatalf("always kept keys = %q, want the full sync key", backup.AlwaysKeptSettingKeys())
	}

	if backup.IsKeptSettingKey(principal.SettingFullSync) {
		t.Fatal("a swap decision can name the full sync key")
	}
}
