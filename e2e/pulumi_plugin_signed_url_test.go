//go:build e2e

package e2e_test

import (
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

// TestPulumiPluginSignedURL installs a private plugin with the real Pulumi
// CLI: pulumi plugin install resource <namespace>/<name> <version>. The CLI
// asks the registry lookup of the backend with its access token, and
// downloads the archive from the signed URL of the answer with no
// credential. It runs for each Pulumi CLI version of the matrix.
func TestPulumiPluginSignedURL(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the plugin fixture holds a linux_amd64 archive only")
	}

	tool := e2e.Pulumi()

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			cli := installCLI(t, tool, label)

			// An older CLI does not ask the registry lookup of the backend.
			// The docs page names the oldest version that the suite proves.
			if registry.CompareVersions(cli.Version, minRegistryLookupCLI) < 0 {
				runPluginLookupUnsupported(t, cli)

				return
			}

			runPluginSignedURL(t, cli)
		})
	}
}

// minRegistryLookupCLI is the oldest Pulumi CLI version of the matrix that
// installs a private plugin through the registry lookup of the backend.
const minRegistryLookupCLI = "3.250.0"

// runPluginLookupUnsupported proves that an older CLI fails with no request to
// the registry lookup, so the docs page gives the minimum version.
func runPluginLookupUnsupported(t *testing.T, cli e2e.Install) {
	t.Helper()

	ctx := t.Context()
	env := e2e.NewEnvOverTLS(ctx, t, cli, e2e.StoreSQLite)

	const older = "plugin install with an older CLI"

	env.Step(ctx, t, failStep(older, func(e2e.Result) error {
		entries := stepEntries(env, older)
		for i := range entries {
			if strings.HasPrefix(entries[i].Path, "/api/registry/") {
				return fmt.Errorf("%w: the older CLI asked the registry lookup", errUnexpected)
			}
		}

		return nil
	}, "plugin", "install", "resource", e2e.Namespace+"/"+pluginName, "1.0.0"))
}

func runPluginSignedURL(t *testing.T, cli e2e.Install) {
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

	const install = "plugin install with the namespace form"

	lookup := "/api/registry/packages/private/" + e2e.Namespace + "/" + pluginName + "/versions/1.0.0"

	env.Step(ctx, t, step(install, func(r e2e.Result) error {
		bin := filepath.Join(env.Home(), ".pulumi", "plugins", "resource-"+pluginName+"-v1.0.0",
			"pulumi-resource-"+pluginName)
		if _, err := os.Stat(bin); err != nil {
			return fmt.Errorf("%w: the plugin is not installed: %s %s", errUnexpected, r.Stdout, r.Stderr)
		}

		return checkSignedPluginRequests(env, install, lookup)
	}, "plugin", "install", "resource", e2e.Namespace+"/"+pluginName, "1.0.0"))

	// An unknown version gets 404 from the lookup, and the CLI downloads
	// nothing.
	const missing = "plugin install of an unknown version"

	env.Step(ctx, t, failStep(missing, func(e2e.Result) error {
		entries := stepEntries(env, missing)
		for i := range entries {
			if strings.HasPrefix(entries[i].Path, "/api/dustpan/v1/plugin-downloads/") {
				return fmt.Errorf("%w: a download of an unknown version", errUnexpected)
			}
		}

		return nil
	}, "plugin", "install", "resource", e2e.Namespace+"/"+pluginName, "9.9.9"))

	runPluginOtherNames(t, env, signer)
}

// runPluginOtherNames installs the plugin by its three-part name and by its
// bare name. When a second namespace of the caller holds the plugin, the bare
// name is ambiguous, and the CLI downloads nothing.
func runPluginOtherNames(t *testing.T, env *e2e.Env, signer pgpfixture.Signer) {
	t.Helper()

	ctx := t.Context()
	version := "/api/registry/packages/private/" + e2e.Namespace + "/" + pluginName + "/versions/1.0.0"

	for _, form := range []struct{ step, name, lookup string }{
		{"plugin install with the three-part name", "private/" + e2e.Namespace + "/" + pluginName, version},
		{"plugin install with the bare name", pluginName, "/api/registry/packages"},
	} {
		// Without the remove, the CLI finds the plugin and asks nothing.
		env.Step(ctx, t, step(form.step+": remove the plugin", nil,
			"plugin", "rm", "resource", pluginName, "1.0.0", "--yes"))
		env.Step(ctx, t, step(form.step, func(e2e.Result) error {
			return checkSignedPluginRequests(env, form.step, form.lookup)
		}, "plugin", "install", "resource", form.name, "1.0.0"))
	}

	const second = "plugins"

	made, err := env.APIStatusHeaders(ctx, http.MethodPost, "/api/server/namespaces", `{"name":"`+second+`"}`)
	if err != nil || made.Status != http.StatusCreated {
		t.Fatalf("make the second namespace = %d %s, %v", made.Status, made.Body, err)
	}

	api := registryAPI{env: env, base: "/api/dustpan/v1/namespaces/" + second + "/registry"}
	api.addKey(ctx, t, signer)

	p := buildPlugin(t, signer, "1.0.0", "linux_amd64")
	if resp := api.publishPlugin(ctx, t, p, p.files()); resp.Status != http.StatusOK {
		t.Fatalf("publish in the second namespace = %d %s", resp.Status, resp.Body)
	}

	const ambiguous = "plugin install with an ambiguous bare name"

	env.Step(ctx, t, step(ambiguous+": remove the plugin", nil,
		"plugin", "rm", "resource", pluginName, "1.0.0", "--yes"))
	env.Step(ctx, t, failStep(ambiguous, func(r e2e.Result) error {
		entries := stepEntries(env, ambiguous)
		for i := range entries {
			if strings.HasPrefix(entries[i].Path, "/api/dustpan/v1/plugin-downloads/") {
				return fmt.Errorf("%w: a download for an ambiguous name", errUnexpected)
			}
		}

		for _, want := range []string{e2e.Namespace + "/" + pluginName, second + "/" + pluginName} {
			if err := outputContains(want)(r); err != nil {
				return err
			}
		}

		return nil
	}, "plugin", "install", "resource", pluginName, "1.0.0"))
}

// checkSignedPluginRequests checks the requests of the step name: one lookup
// with 200, then one signed download with 200.
func checkSignedPluginRequests(env *e2e.Env, name, lookup string) error {
	var looked, downloaded bool

	entries := stepEntries(env, name)
	for i := range entries {
		e := &entries[i]
		if e.Method != http.MethodGet || e.Status != http.StatusOK {
			continue
		}

		looked = looked || e.Path == lookup
		downloaded = downloaded || (strings.HasPrefix(e.Path, "/api/dustpan/v1/plugin-downloads/pu1.") &&
			strings.HasSuffix(e.Path, "/pulumi-resource-"+pluginName+"-v1.0.0-linux-amd64.tar.gz"))
	}

	if !looked || !downloaded {
		return fmt.Errorf("%w: lookup %t, signed download %t", errUnexpected, looked, downloaded)
	}

	return nil
}
