package dustpan_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestHousekeepingServicesDoNotUseTheNamespaceServicePrincipal proves that no
// housekeeping service makes, reads or decides the principal of a namespace
// service. The namespace service principal starts every triggered plan, so a
// sweep that ran as it would hold the start of a plan. The test reads the
// source files of the housekeeping services only, from the root of the module.
func TestHousekeepingServicesDoNotUseTheNamespaceServicePrincipal(t *testing.T) {
	t.Parallel()

	files := []string{
		"pkg/stack/superseded_sweep.go",
		"pkg/workspace/sweep_access.go",
		"pkg/job/artifactsweep.go",
		"internal/registry/sweep/sweep.go",
		"pkg/job/reconcile.go",
		"pkg/savedview/service.go",
		"internal/localusersvc/locks.go",
		"internal/agent/reaper.go",
		"pkg/history/redaction.go",
		"pkg/history/expire.go",
		"pkg/workspace/service.go",
	}

	// These are the names in package identity that make or decide the
	// principal of a namespace service. identity.NamespaceService without the
	// parenthesis also finds a use as a value.
	names := []string{
		"identity.NamespaceService(",
		"identity.NamespaceService",
		"NamespaceServiceSubject",
		"NamespaceServiceOf",
		"NamespaceServiceRule",
		"IsNamespaceService",
	}

	root, err := os.OpenRoot(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("open the module root: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the module root: %v", closeErr)
		}
	})

	for _, file := range files {
		text, readErr := root.ReadFile(filepath.FromSlash(file))
		if readErr != nil {
			t.Fatalf("read %s: %v", file, readErr)
		}

		for _, name := range names {
			if strings.Contains(string(text), name) {
				t.Errorf("%s uses %s, want no use of the namespace service principal", file, name)
			}
		}
	}
}

// TestHousekeepingPrincipalsAreNotNamespaceServices proves that the principal
// of no housekeeping purpose has a reserved subject.
func TestHousekeepingPrincipalsAreNotNamespaceServices(t *testing.T) {
	t.Parallel()

	for _, purpose := range principal.HousekeepingPurposes() {
		if identity.IsNamespaceServiceSubject(principal.Housekeeping(purpose).Subject) {
			t.Errorf("principal of %s has a reserved subject", purpose.Name())
		}
	}
}
