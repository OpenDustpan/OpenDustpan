package dustpan

import (
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
)

// TestPluginIssuersOf proves that the registry service gets both readers from
// the built-in store: without the second one, the URL of a temporary
// administrator would not end with it.
func TestPluginIssuersOf(t *testing.T) {
	t.Parallel()

	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close the store: %v", closeErr)
		}
	})

	cfg := defaultSettings()
	cfg.namespaceStore = st

	principals, tempAdmins := pluginIssuersOf(cfg)
	if principals == nil || tempAdmins == nil {
		t.Fatalf("readers = %v and %v, want both", principals, tempAdmins)
	}
}
