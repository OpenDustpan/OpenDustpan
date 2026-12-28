//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// foreignUser owns the file or the directory of a row that user 0 with no
// capability cannot use.
const foreignUser = 3000

// rootToolCase is one run of a real tool as a step of a launcher that is user 0
// and has no step user.
type rootToolCase struct {
	name string
	tool e2e.Tool
	// foreign names what foreignUser owns: "", "cache" or "source".
	foreign string
	// output is a text that the output of the tool must have.
	output string
}

// rootToolRun holds the directories of one rootToolCase.
type rootToolRun struct {
	work, checkout, cache string
	// out is the file that gets the output of the tool.
	out string
}

// TestRootLauncherRunsTheRealTools drives the real launcher binary as user 0
// with capabilities and no step user, and with a real OpenTofu and a real Pulumi
// CLI as its steps. The launcher drops its capabilities, so user 0 has no
// CAP_DAC_OVERRIDE. The tools must still read the checkout, fill their plugin
// cache and write their files, when user 0 owns them. When another user owns the
// cache or the source file, the step fails with the message of the tool, and the
// launcher reports it.
//
// The server plans steps for OpenTofu only and refuses a job of a Pulumi stack.
// The launcher does not know the tool of a step. So in the rows of the Pulumi
// CLI, the program "tofu" of the two default steps is a script that starts the
// real Pulumi CLI.
//
// A user other than user 0 runs the rows with no foreign owner in a new user
// namespace, and skips the other rows.
func TestRootLauncherRunsTheRealTools(t *testing.T) {
	t.Parallel()

	store := launcherStores(t)[0]
	attr := rootAttr(t)
	bin := buildLauncherBinary(t)
	fetcher := sharedFetcher(t)

	for _, tt := range []rootToolCase{
		{"opentofu", e2e.OpenTofu(), "", "Plan: 1 to add, 0 to change, 0 to destroy."},
		{"opentofu_cache_of_another_user", e2e.OpenTofu(), "cache", "Failed to install provider"},
		{"opentofu_source_of_another_user", e2e.OpenTofu(), "source", "Failed to read file"},
		{"pulumi", e2e.Pulumi(), "", "greeting"},
		{"pulumi_cache_of_another_user", e2e.Pulumi(), "cache", "permission denied"},
		{"pulumi_source_of_another_user", e2e.Pulumi(), "source", "permission denied"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.foreign != "" && os.Geteuid() != 0 {
				t.Skip("needs user 0 to give a file to another user")
			}

			cli := installShareCLI(t, fetcher, tt.tool, tt.tool.Single())
			run, shim := prepareRootTool(t, fetcher, &tt, cli)
			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			c := claimAPhase(t, env)

			cmd, stderr := startLauncher(t, env, &launcherCall{
				bin: bin, handoff: c.handoff, shim: shim, workDir: run.work, attr: attr,
			})
			code := waitLauncher(t, cmd)
			out := readFileIn(t, run.out)
			t.Logf("the launcher ended with %d:\n%s\nthe tool wrote:\n%s", code, stderr, out)

			// A failed step is a result of the phase, not of the launcher.
			if code != int(launcher.ExitOK) {
				t.Fatalf("the launcher ended with %d, want 0", code)
			}

			if !strings.HasPrefix(out, "0\nCapEff:\t0000000000000000\n") || !strings.Contains(out, tt.output) {
				t.Fatalf("the tool must run as user 0 with no capability and write %q", tt.output)
			}

			if tt.foreign != "" {
				firstStepFailed(t, env, c.job)

				return
			}

			readsThePhase(t, env, c.job)
			wantPlugin(t, run.cache)
		})
	}
}

// rootAttr returns the attributes that make a child user 0 with capabilities.
func rootAttr(t *testing.T) *syscall.SysProcAttr {
	t.Helper()

	attr := new(syscall.SysProcAttr)
	if os.Geteuid() != 0 {
		attr.Cloneflags = syscall.CLONE_NEWUSER
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Geteuid(), Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getegid(), Size: 1}}
	}

	grep, err := exec.LookPath("grep")
	if err != nil {
		t.Skip("needs grep")
	}

	// The control: without a capability, the test proves nothing.
	control := process(grep, []string{"^CapEff:", "/proc/self/status"}, nil)
	control.SysProcAttr = attr

	out, err := control.Output()
	if err != nil || strings.Contains(string(out), "0000000000000000") {
		reason := fmt.Sprintf("needs user 0 with capabilities or a user namespace: %q, %v", out, err)
		if os.Getenv("CI") != "" {
			t.Fatal(reason)
		}

		t.Skip(reason)
	}

	return attr
}

// toolSource is the source file that a tool reads in the checkout, and the script
// that starts the tool.
type toolSource struct {
	path, script string
}

// prepareRootTool makes the directories of the run and the source of the tool,
// gives the foreign part to foreignUser, and returns the text of the program
// "tofu".
func prepareRootTool(t *testing.T, fetcher *e2e.Fetcher, tt *rootToolCase, cli e2e.Install) (rootToolRun, string) {
	t.Helper()

	base := t.TempDir()
	run := rootToolRun{
		work: filepath.Join(base, "work"), checkout: filepath.Join(base, "work", "checkout"),
		cache: filepath.Join(base, "cache"), out: filepath.Join(base, "out"),
	}

	for _, dir := range []string{run.checkout, run.cache} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("make %s: %v", dir, err)
		}
	}

	// The first lines of the output show the user and the capabilities of the
	// step. The script holds no credential of the server. Descriptor 3 is the
	// output that the launcher reads: the readable plan goes there.
	head := "#!/bin/sh\nset -e\nexec 3>&1 >>'" + run.out + "' 2>&1\nid -u\ngrep '^CapEff:' /proc/self/status\n"

	var source toolSource

	if tt.tool.Name == e2e.ToolTofu {
		source = tofuRootTool(t, &run, cli)
	} else {
		source = pulumiRootTool(t, fetcher, &run, cli)
	}

	switch tt.foreign {
	case "cache":
		// The mode 0755 lets user 0 read the cache, but not write it.
		giveAway(t, run.cache, 0o755)
	case "source":
		giveAway(t, source.path, 0o600)
	default:
		// User 0 owns each file.
	}

	return run, head + source.script
}

// giveAway sets the mode of path and gives it to foreignUser.
func giveAway(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()

	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("set the mode of %s: %v", path, err)
	}

	if err := os.Chown(path, foreignUser, foreignUser); err != nil {
		t.Fatalf("give %s to the user %d: %v", path, foreignUser, err)
	}
}

// tofuRootTool writes a configuration with one provider, and returns its path
// and the script that starts OpenTofu with TF_PLUGIN_CACHE_DIR. The provider
// comes from the mirror of the suite.
func tofuRootTool(t *testing.T, run *rootToolRun, cli e2e.Install) toolSource {
	t.Helper()

	cache, err := e2e.CacheDir()
	if err != nil {
		t.Fatalf("find the cache directory: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), installLimit)
	defer cancel()

	mirror := &e2e.ProviderMirror{Client: http.DefaultClient, CacheDir: cache, ReleaseURL: "", Pins: nil}
	e2e.SetMirrorFetcher(mirror, e2e.InstallFetcher(cli))

	if err = mirror.Fill(ctx); err != nil {
		t.Fatalf("fill the provider mirror: %v", err)
	}

	config := filepath.Join(filepath.Dir(run.work), "tofurc")
	writeFileIn(t, config,
		fmt.Sprintf("provider_installation {\n  filesystem_mirror {\n    path = %q\n  }\n}\n", mirror.Dir()))

	source := filepath.Join(run.checkout, "main.tf")
	writeFileIn(t, source, fmt.Sprintf(`terraform {
  required_providers {
    random = {
      source  = "hashicorp/random"
      version = %q
    }
  }
}

resource "random_pet" "greeting" {}
`, e2e.RandomProviderVersion))

	return toolSource{path: source, script: "export TF_PLUGIN_CACHE_DIR='" + run.cache + "' TF_CLI_ARGS=-no-color\n" +
		"export TF_CLI_CONFIG_FILE='" + config + "'\n" +
		"if [ \"$1\" = show ]; then exec '" + cli.Binary() + "' \"$@\" >&3; fi\n" +
		"exec '" + cli.Binary() + "' \"$@\"\n"}
}

// pulumiRootTool writes a Pulumi program, and returns its path and the script
// that starts the Pulumi CLI with PULUMI_HOME, which holds the plugin cache. The
// step init installs a plugin and makes a stack, and the step plan runs a
// preview. The state is in a directory, so the script needs no token. The job is
// an OpenTofu job, so the script also writes the plan file and the readable plan.
func pulumiRootTool(t *testing.T, fetcher *e2e.Fetcher, run *rootToolRun, cli e2e.Install) toolSource {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), installLimit)
	defer cancel()

	plugin, err := fetcher.TerraformPlugin(ctx)
	if err != nil {
		t.Fatalf("fetch the Pulumi plugin: %v", err)
	}

	yaml, err := fetcher.YAMLPlugin(ctx, cli)
	if err != nil {
		t.Fatalf("fetch the YAML plugin: %v", err)
	}

	// The CLI cannot download the plugin here, so a CLI that does not ship it
	// gets it from the verified archive.
	installYAML := ""
	if yaml != "" {
		installYAML = "  pulumi plugin install language yaml " + e2e.YAMLPluginVersion + " --exact --file '" + yaml + "'\n"
	}

	source := filepath.Join(run.checkout, "Pulumi.yaml")
	writeFileIn(t, source, "name: root\nruntime: yaml\noutputs:\n  greeting: hello\n")

	state := filepath.Join(filepath.Dir(run.work), "state")
	if err = os.Mkdir(state, 0o700); err != nil {
		t.Fatalf("make the state directory: %v", err)
	}

	return toolSource{path: source, script: "export PULUMI_HOME='" + run.cache + "'\n" +
		"export PULUMI_BACKEND_URL='file://" + state + "'\n" +
		"export PULUMI_CONFIG_PASSPHRASE=e2e PULUMI_SKIP_UPDATE_CHECK=true\n" +
		"export PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION=true PATH='" + cli.Dir + "':\"$PATH\"\n" +
		"if [ \"$1\" = init ]; then\n" +
		"  pulumi plugin install resource terraform " + e2e.TerraformPluginVersion + " --exact --file '" + plugin + "'\n" +
		installYAML +
		"  exec pulumi stack init dev --non-interactive\n" +
		"fi\n" +
		"if [ \"$1\" = show ]; then echo '{}' >&3; exit; fi\n" +
		"pulumi preview --stack dev --non-interactive\n" + writePlan}
}

// firstStepFailed checks that the job failed at its first step, with the exit
// code of the tool, and that no later step ran.
func firstStepFailed(t *testing.T, env *e2e.Env, jobID string) {
	t.Helper()

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the job with the failed step", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, jobID), Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc launcherJob
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("decode job: %w", err)
			}

			if doc.State != "failed" || len(doc.Phases) == 0 || len(doc.Phases[0].Steps) != 1 ||
				doc.Phases[0].Steps[0].ExitCode == nil || *doc.Phases[0].Steps[0].ExitCode == 0 {
				return fmt.Errorf("%w: want a failed job with one failed step: %s", errLauncherRun, body)
			}

			return nil
		},
	})
}

// wantPlugin checks that the tool wrote a plugin in its cache.
func wantPlugin(t *testing.T, cache string) {
	t.Helper()

	found := false

	err := filepath.WalkDir(cache, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && (strings.HasPrefix(entry.Name(), "terraform-provider-random") ||
			strings.HasPrefix(entry.Name(), "pulumi-resource-terraform")) {
			found = true
		}

		return err
	})
	if err != nil || !found {
		t.Fatalf("the cache %s has no plugin: %v", cache, err)
	}
}

// writeFileIn writes a new file with mode 0600.
func writeFileIn(t *testing.T, path, text string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// readFileIn reads the file at path. A file that is not there gives no text.
func readFileIn(t *testing.T, path string) string {
	t.Helper()

	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatalf("open the directory of %s: %v", path, err)
	}

	raw, readErr := root.ReadFile(filepath.Base(path))
	if closeErr := root.Close(); closeErr != nil {
		t.Errorf("close the directory of %s: %v", path, closeErr)
	}

	if readErr != nil {
		t.Logf("read %s: %v", path, readErr)
	}

	return string(raw)
}
