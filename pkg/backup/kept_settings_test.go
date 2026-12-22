package backup_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestRestoreKeepsTheFullSyncSetting proves that a restore that keeps the
// access tables keeps the live full sync setting too. A backup could otherwise
// turn full sync on without the check of the settings API.
func TestRestoreKeepsTheFullSyncSetting(t *testing.T) {
	t.Parallel()

	if !backup.IsKeptSettingKey(principal.SettingFullSync) {
		t.Fatalf("IsKeptSettingKey(%q) = false, want true", principal.SettingFullSync)
	}

	d := backup.PlainSwap(true)
	if !slices.Contains(d.KeepSettingKeys, principal.SettingFullSync) {
		t.Fatalf("kept keys = %q, want the full sync key", d.KeepSettingKeys)
	}

	d.KeepSettingKeys = []string{backup.SettingRestoreAccessTables}
	if err := backup.ValidateSwapDecision(d); err == nil {
		t.Fatal("a decision that does not keep the full sync row passed")
	}
}
