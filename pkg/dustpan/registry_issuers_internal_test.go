package dustpan

import (
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/internal/store/sqlite"
)

// TestBindPluginIssuers proves that the registry service gets both readers from
// the built-in store: without the second one, the URL of a temporary
// administrator would not end with it.
func TestBindPluginIssuers(t *testing.T) {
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

	var config service.Config

	bindPluginIssuers(cfg, &config)

	if config.Principals == nil || config.TempAdmins == nil {
		t.Fatalf("readers = %v and %v, want both", config.Principals, config.TempAdmins)
	}
}
