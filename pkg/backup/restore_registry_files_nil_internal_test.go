package backup

import (
	"errors"
	"testing"
)

// TestRestoreRegistryFilesRefusesNilMap sends a manifest without the registry
// file object straight to the registry file step, as if parseManifest and
// RestoreRegistryFiles had not checked it. The step refuses the manifest as
// corrupt and does not report success with no files restored.
func TestRestoreRegistryFilesRefusesNilMap(t *testing.T) {
	t.Parallel()

	var manifest Manifest

	err := keyService(nil).restoreRegistryFiles(t.Context(), noFence(), keyInput(), checkedManifest{Manifest: manifest})
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("restoreRegistryFiles(nil RegistryFiles) = %v, want ErrCorrupt", err)
	}
}
