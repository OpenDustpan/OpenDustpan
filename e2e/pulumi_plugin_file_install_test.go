//go:build e2e

package e2e_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/registry/pgpfixture"
)

// fileInstallBlock matches the commands of the docs page that install a plugin
// without the registry lookup. The other commands of the page are sh blocks.
var fileInstallBlock = regexp.MustCompile("(?s)```bash\n(.*?)```")

// TestPulumiPluginFileInstall runs the two ways of the docs page that need no
// registry lookup, as written, with each Pulumi CLI version of the matrix: the
// opendustpan command and the curl commands. An older CLI has no lookup, so it
// needs one of them.
func TestPulumiPluginFileInstall(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the plugin fixture holds a linux_amd64 archive only")
	}

	raw, err := os.ReadFile("../" + pluginDocsPage)
	if err != nil {
		t.Fatalf("read %s: %v", pluginDocsPage, err)
	}

	blocks := fileInstallBlock.FindAllStringSubmatch(string(raw), -1)
	if len(blocks) != 2 {
		t.Fatalf("%s holds %d bash blocks, want 2", pluginDocsPage, len(blocks))
	}

	tool := e2e.Pulumi()

	for _, label := range tool.Versions() {
		t.Run(label, func(t *testing.T) {
			t.Parallel()

			cli := installCLI(t, tool, label)
			env := e2e.NewEnvOverTLS(t.Context(), t, cli, e2e.StoreSQLite)
			api := pluginAPI(env)
			signer := pgpfixture.NewSigner(t)
			api.addKey(t.Context(), t, signer)

			p := buildPlugin(t, signer, "1.0.0", "linux_amd64")
			if resp := api.publishPlugin(t.Context(), t, p, p.files()); resp.Status != http.StatusOK {
				t.Fatalf("publish = %d %s", resp.Status, resp.Body)
			}

			installWithCommand(t, env, cli, blocks[0][1])
			installWithCurl(t, env, cli, blocks[1][1])
			installWithNoNetwork(t, env, cli)
		})
	}
}

// fileInstallEnv returns the variables of one install: a new Pulumi home, and
// the Pulumi CLI cli first in PATH.
func fileInstallEnv(t *testing.T, cli e2e.Install) (string, []string) {
	t.Helper()

	home := t.TempDir()

	return home, []string{
		"PULUMI_HOME=" + home, "HOME=" + t.TempDir(), "PULUMI_SKIP_UPDATE_CHECK=true",
		"PATH=" + cli.Dir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
}

// installWithCommand runs the opendustpan command of the docs page.
func installWithCommand(t *testing.T, env *e2e.Env, cli e2e.Install, block string) {
	t.Helper()

	words := strings.Fields(strings.ReplaceAll(block, docsHost, env.URL))
	if len(words) < 5 || words[0] != "opendustpan" {
		t.Fatalf("the docs command is %q, want an opendustpan command", block)
	}

	// The test server has its own CA. The page names --ca-file for this.
	words = slices.Insert(words, 4, "--ca-file", env.CABundle())

	home, vars := fileInstallEnv(t, cli)
	vars = append(vars, "DUSTPAN_ADMIN_TOKEN="+env.TokenA())

	res := env.RunBinaryWithEnv(t.Context(), t, vars, words[1:]...)
	if res.ExitCode != 0 || !strings.Contains(res.Stderr, `running "`+filepath.Join(cli.Dir, "pulumi")+`"`) {
		t.Fatalf("the command exits %d: %s %s", res.ExitCode, res.Stdout, res.Stderr)
	}

	wantFileInstalled(t, home)

	// The server holds no version 9.9.9: the command runs no Pulumi CLI.
	words[len(words)-1] = "9.9.9"

	res = env.RunBinaryWithEnv(t.Context(), t, vars, words[1:]...)
	if res.ExitCode != 1 || strings.Contains(res.Stderr, "running ") {
		t.Fatalf("the install of an unknown version exits %d: %s", res.ExitCode, res.Stderr)
	}
}

// installWithNoNetwork proves that the Pulumi CLI sends no request through a
// proxy in the install of a file. The command gives it no proxy variable, so a script
// between them sets a proxy that refuses and counts each request. An install
// from the public registry is the control: it must reach the proxy.
func installWithNoNetwork(t *testing.T, env *e2e.Env, cli e2e.Install) {
	t.Helper()

	var requests atomic.Int64

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()

	script := "#!/bin/sh\nexport HTTPS_PROXY='" + proxy.URL + "' HTTP_PROXY='" + proxy.URL +
		"'\nexec '" + filepath.Join(cli.Dir, "pulumi") + "' \"$@\"\n"
	scripts := t.TempDir()

	root, err := os.OpenRoot(scripts)
	if err != nil {
		t.Fatal(err)
	}

	err = errors.Join(root.WriteFile("pulumi", []byte(script), 0o700), root.Close())
	if err != nil {
		t.Fatal(err)
	}

	home, vars := fileInstallEnv(t, cli)

	// The directory of the plugins can be a link.
	plugins := t.TempDir()
	if err := os.Symlink(plugins, filepath.Join(home, "plugins")); err != nil {
		t.Fatal(err)
	}

	res := env.RunBinaryWithEnv(t.Context(), t, append(vars, "DUSTPAN_ADMIN_TOKEN="+env.TokenA()),
		"registry", "plugin", "install", "--server", env.URL, "--ca-file", env.CABundle(),
		"--pulumi", filepath.Join(scripts, "pulumi"),
		e2e.Namespace+"/"+pluginName, "1.0.0")
	if res.ExitCode != 0 || requests.Load() != 0 {
		t.Fatalf("the install behind the proxy exits %d with %d requests: %s",
			res.ExitCode, requests.Load(), res.Stderr)
	}

	wantFileInstalled(t, home)

	if left, err := os.ReadDir(plugins); err != nil || len(left) == 0 {
		t.Fatalf("the directory behind the link holds %v, %v; want the plugin", left, err)
	}

	control := exec.CommandContext(t.Context(), "sh", "-s", "plugin", "install", "resource", "random", "4.16.0")
	control.Stdin = strings.NewReader(script)
	control.Dir = t.TempDir()
	control.Env = vars

	if out, err := control.CombinedOutput(); err == nil || requests.Load() == 0 {
		t.Fatalf("the public install sent %d requests to the proxy, %v: %s", requests.Load(), err, out)
	}
}

// installWithCurl runs the curl commands of the docs page with bash.
func installWithCurl(t *testing.T, env *e2e.Env, cli e2e.Install, block string) {
	t.Helper()

	home, vars := fileInstallEnv(t, cli)

	cmd := exec.CommandContext(t.Context(), "bash", "-s")
	cmd.Dir = t.TempDir()
	cmd.Stdin = strings.NewReader(strings.ReplaceAll(block, docsHost, env.URL))
	cmd.Env = slices.Concat(vars, []string{"TOKEN=" + env.TokenA(), "CURL_CA_BUNDLE=" + env.CABundle(), "NO_PROXY=*"})

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the curl commands of the page failed: %v: %s", err, out)
	}

	wantFileInstalled(t, home)
}

// wantFileInstalled fails t unless home, the value of PULUMI_HOME, holds the
// plugin.
func wantFileInstalled(t *testing.T, home string) {
	t.Helper()

	bin := filepath.Join(home, "plugins", "resource-"+pluginName+"-v1.0.0", "pulumi-resource-"+pluginName)
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("the plugin is not installed: %v", err)
	}
}
