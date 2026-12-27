package principal_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

// TestFullSyncOnFailsClosed proves that only the exact text "true" turns full
// sync on.
func TestFullSyncOnFailsClosed(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"", "false", "TRUE", "True", "1", "yes", " true", "true\n", "true\x00"} {
		if principal.FullSyncOn(value) {
			t.Errorf("FullSyncOn(%q) = true, want false", value)
		}
	}

	if !principal.FullSyncOn("true") {
		t.Error(`FullSyncOn("true") = false, want true`)
	}
}

// TestFullSyncDeclaration proves that the setting is off by default, that only
// the database layer holds it, and that each change needs a fresh step.
func TestFullSyncDeclaration(t *testing.T) {
	t.Parallel()

	reg, err := setting.NewRegistry(principal.FullSyncSettingDeclarations())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	d, ok := reg.Lookup(setting.LevelInstallation, principal.SettingFullSync)
	if !ok || d.Default != "false" || !d.Database {
		t.Fatalf("declaration = %+v (found %t), want a database setting with the default false", d, ok)
	}

	if !d.ReducesSecurity("false", "true") || !d.ReducesSecurity("true", "false") {
		t.Fatal("a change of full sync needs no fresh step, want one for each direction")
	}
}
