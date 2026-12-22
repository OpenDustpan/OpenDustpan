package run

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// TestAddToolFilesRefusesAnUnknownTool checks that a tool with no known
// delivery of its credentials is refused: the step does not start.
//
// Removal test: return nil for the error of launcher.DeliveryFor.
func TestAddToolFilesRefusesAnUnknownTool(t *testing.T) {
	t.Parallel()

	for _, tool := range []string{"", "terraform", "OpenTofu", "opentofu\n"} {
		a := assignmentOf("", "")
		a.Tool = tool
		r := guardRun(t, newGuardTransport(), a)
		files := map[string]string{}

		err := r.addToolFiles(t.TempDir(), files)
		if !errors.Is(err, ErrToolFiles) || !errors.Is(err, launcher.ErrNoCredentials) || len(files) != 0 {
			t.Errorf("tool %q: %v and %v, want ErrToolFiles and no variable", tool, err, files)
		}
	}
}

// TestAddToolFilesRefusesASecondVariable checks that a credential file cannot
// replace the configuration of the launcher.
//
// Removal test: remove the check of addToolVar.
func TestAddToolFilesRefusesASecondVariable(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	files := map[string]string{launcher.EnvOpenTofuConfig: "/profile/evil"}

	if err := r.addToolFiles(t.TempDir(), files); !errors.Is(err, ErrToolFiles) {
		t.Fatalf("addToolFiles = %v, want ErrToolFiles", err)
	}

	if files[launcher.EnvOpenTofuConfig] != "/profile/evil" {
		t.Fatalf("the variable changed to %q", files[launcher.EnvOpenTofuConfig])
	}
}
