//go:build e2e

package e2e_test

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
	"opendustpan.org/opendustpan/pkg/registry"
)

// pluginUpProgram uses a resource of the private plugin at one version.
const pluginUpProgram = "name: " + e2e.Project + "\nruntime: yaml\nresources:\n  charge:\n    type: " + pluginName +
	":index:Charge\n    options:\n      version: 1.0.0\n"

// TestPulumiPluginBeforeUp proves what pulumi up asks the server for. With no
// installed plugin, pulumi up does not install the private one. After pulumi
// plugin install, it finds the plugin and downloads nothing. The fixture is no
// real provider, so pulumi up fails when it starts it: the test reads the
// requests and the path of the program that did not start.
func TestPulumiPluginBeforeUp(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the plugin fixture holds a linux_amd64 archive only")
	}

	tool := e2e.Pulumi()

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			cli := installCLI(t, tool, label)
			if registry.CompareVersions(cli.Version, minRegistryLookupCLI) < 0 {
				t.Skip("this Pulumi CLI does not ask the registry lookup")
			}

			runPluginBeforeUp(t, cli)
		})
	}
}

func runPluginBeforeUp(t *testing.T, cli e2e.Install) {
	t.Helper()

	ctx := t.Context()
	env := e2e.NewEnvOverTLS(ctx, t, cli, e2e.StoreSQLite)
	api := pluginAPI(env)
	signer := pgpfixture.NewSigner(t)
	api.addKey(ctx, t, signer)

	p := buildPlugin(t, signer, "1.0.0", "linux_amd64")
	if resp := api.publishPlugin(ctx, t, p, p.files()); resp.Status != http.StatusOK {
		t.Fatalf("publish = %d %s", resp.Status, resp.Body)
	}

	env.WritePulumiProject(t, pluginUpProgram)

	stack := e2e.Namespace + "/" + e2e.Project + "/plugin"
	env.Step(ctx, t, step("stack init for the plugin", nil, "stack", "init", stack))

	noDownload := func(name string) error {
		entries := stepEntries(env, name)
		for i := range entries {
			if strings.HasPrefix(entries[i].Path, "/api/dustpan/v1/plugin-downloads/") {
				return fmt.Errorf("%w: pulumi up downloaded the plugin", errUnexpected)
			}
		}

		return nil
	}

	const fresh = "pulumi up with no installed plugin"

	env.Step(ctx, t, failStep(fresh, func(r e2e.Result) error {
		if err := outputContains(pluginName)(r); err != nil {
			return err
		}

		dir := filepath.Join(env.Home(), ".pulumi", "plugins", "resource-"+pluginName+"-v1.0.0")
		_, err := os.Lstat(dir)
		if err == nil {
			return fmt.Errorf("%w: the first up installed the private plugin", errUnexpected)
		}

		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("check the private plugin directory: %w", err)
		}

		return noDownload(fresh)
	}, "up", "--yes", "--skip-preview", "--stack", stack))

	env.Step(ctx, t, step("plugin install before pulumi up", nil,
		"plugin", "install", "resource", e2e.Namespace+"/"+pluginName, "1.0.0"))

	const installed = "pulumi up after the plugin install"

	env.Step(ctx, t, failStep(installed, func(r e2e.Result) error {
		resource := filepath.Join(
			"resource-"+pluginName+"-v1.0.0", "pulumi-resource-"+pluginName,
		)
		if err := outputContains(resource)(r); err != nil {
			return err
		}

		return noDownload(installed)
	}, "up", "--yes", "--skip-preview", "--stack", stack))
}
