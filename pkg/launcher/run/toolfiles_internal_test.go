package run

import (
	"errors"
	"maps"
	"strings"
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

		err := r.addToolFiles(t.TempDir(), "job-token", nil, files)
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

	if err := r.addToolFiles(t.TempDir(), "job-token", nil, files); !errors.Is(err, ErrToolFiles) {
		t.Fatalf("addToolFiles = %v, want ErrToolFiles", err)
	}

	if files[launcher.EnvOpenTofuConfig] != "/profile/evil" {
		t.Fatalf("the variable changed to %q", files[launcher.EnvOpenTofuConfig])
	}
}

// TestAddToolFilesRefusesAnEmptyToken checks that a tool step with no job token
// is refused, for each delivery.
//
// Removal test: remove the check of the token from addToolFiles.
func TestAddToolFilesRefusesAnEmptyToken(t *testing.T) {
	t.Parallel()

	for _, tool := range []launcher.Tool{launcher.ToolOpenTofu, launcher.ToolPulumi} {
		a := assignmentOf("", "")
		a.Tool = string(tool)
		r := guardRun(t, newGuardTransport(), a)
		files := map[string]string{}

		err := r.addToolFiles(t.TempDir(), "", nil, files)
		if !errors.Is(err, launcher.ErrNoCredentials) || len(files) != 0 {
			t.Errorf("tool %q: %v and %v, want ErrNoCredentials and no variable", tool, err, files)
		}
	}
}

// TestAddToolFilesRefusesASecondPluginDirectory checks that a step cannot name
// another directory where OpenTofu looks for its credentials helper.
//
// Removal test: remove the check of envDataHome from addToolFiles.
func TestAddToolFilesRefusesASecondPluginDirectory(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	files := map[string]string{}

	err := r.addToolFiles(t.TempDir(), "job-token", map[string]string{"XDG_DATA_HOME": "/work/data"}, files)
	if err == nil || !errors.Is(err, ErrToolFiles) || !strings.Contains(err.Error(), "XDG_DATA_HOME") ||
		len(files) != 0 {
		t.Fatalf("addToolFiles = %v and %v, want ErrToolFiles with the name and no variable", err, files)
	}
}

// TestAddToolFilesPulumiVariables checks the Pulumi delivery: a step cannot name
// another credentials file, a credential file cannot replace a variable, and the
// server URL has no slash at its end, as in the credentials file.
//
// Removal test: remove the check of envPulumiOtherFile or of addToolVar.
func TestAddToolFilesPulumiVariables(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		step, files map[string]string
		refused     string
	}{
		"another credentials file": {map[string]string{"PULUMI_CREDENTIALS_PATH": "/work"}, nil, "PULUMI_CREDENTIALS_PATH"},
		"a second variable":        {nil, map[string]string{launcher.EnvPulumiHome: "/evil"}, launcher.EnvPulumiHome},
		"no conflict":              {nil, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a := assignmentOf("", "")
			a.Tool, a.ServerURL = string(launcher.ToolPulumi), "https://dustpan.example/"
			r := guardRun(t, newGuardTransport(), a)
			r.home = t.TempDir()

			files := map[string]string{}
			maps.Copy(files, tt.files)

			err := r.addToolFiles(t.TempDir(), "job-token", tt.step, files)
			if tt.refused != "" {
				if err == nil || !errors.Is(err, ErrToolFiles) || !strings.Contains(err.Error(), tt.refused) {
					t.Fatalf("addToolFiles = %v, want ErrToolFiles with %s", err, tt.refused)
				}

				return
			}

			if err != nil || files[launcher.EnvPulumiBackend] != "https://dustpan.example" {
				t.Fatalf("addToolFiles = %v, %v, want the URL with no slash at its end", files, err)
			}
		})
	}
}
