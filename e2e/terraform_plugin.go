//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// TerraformPluginVersion pins both the YAML invoke and the provider installed
// in each isolated Pulumi home of TestOutputReadPaths.
const TerraformPluginVersion = "6.0.2"

// YAMLPluginVersion pins the language plugin for a Pulumi CLI that does not
// ship it.
const YAMLPluginVersion = "1.39.2"

// TerraformPlugin returns the verified archive for pulumi plugin install.
// The cross-tool test runs on Linux. The sums are from the v6.0.2 release
// of pulumi/pulumi-terraform. Never look up a missing sum at run time.
func (f *Fetcher) TerraformPlugin(ctx context.Context) (string, error) {
	return f.pulumiPlugin(
		ctx,
		"pulumi-resource-terraform",
		"pulumi-terraform",
		TerraformPluginVersion,
		map[string]string{
			"pulumi-resource-terraform-v6.0.2-linux-amd64.tar.gz": "50be82256af2eb0efa71267c4614ae564f9c6b9f1cc6ab0905ca7b0e984cfcda",
			"pulumi-resource-terraform-v6.0.2-linux-arm64.tar.gz": "1fe9a1904fc6ba3471277caad39da2ff170a7d3a88d2a5cc3ebc053a109476cb",
		},
	)
}

// YAMLPlugin returns the verified archive of the YAML language plugin for
// pulumi plugin install. It returns an empty path when cli ships the plugin.
// A test that turns the plugin download of the CLI off needs it. The sums are
// computed from the archives of the v1.39.2 release of pulumi/pulumi-yaml,
// which has no checksum file. Never look up a missing sum at run time.
func (f *Fetcher) YAMLPlugin(ctx context.Context, cli Install) (string, error) {
	const name = "pulumi-language-yaml"

	_, err := os.Stat(filepath.Join(cli.Dir, name))
	if err == nil {
		return "", nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("look for %s in the CLI: %w", name, err)
	}

	return f.pulumiPlugin(ctx, name, "pulumi-yaml", YAMLPluginVersion, map[string]string{
		"pulumi-language-yaml-v1.39.2-darwin-amd64.tar.gz": "f291497d8e1d15fd32f51071c9e281dc863f491344e9e9a9de6b7b18236d12ef",
		"pulumi-language-yaml-v1.39.2-darwin-arm64.tar.gz": "75d709f80399fb29a83ff41bb4a868f9a59a9052554c0d9cb880d0a2c1f1dbc4",
		"pulumi-language-yaml-v1.39.2-linux-amd64.tar.gz":  "ae51089797c17290120bc31727e2ff4095532cbe60e1e1806318791791b52630",
		"pulumi-language-yaml-v1.39.2-linux-arm64.tar.gz":  "bc85ddba1fcdd020daba42d7f65bd7f2e65def0b0b145da1e249a3ebf6c72cae",
	})
}

// pluginFetcher returns the one Fetcher of f for plugins, so that all tests that
// use f share its downloads. CI keeps the directory in a cache entry of its own.
func (f *Fetcher) pluginFetcher() *Fetcher {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.plugins == nil {
		f.plugins = newFetcher(f.Client, filepath.Join(f.CacheDir, "pulumi-plugins"))
		f.plugins.pause = f.pause
	}

	return f.plugins
}

// pulumiPlugin returns the verified archive of the plugin name at version,
// from the releases of repo. It refuses a platform with no sum in pinned.
func (f *Fetcher) pulumiPlugin(
	ctx context.Context, name, repo, version string, pinned map[string]string,
) (string, error) {
	tool := Tool{
		Name:       name,
		binary:     name,
		ReleaseURL: "https://github.com/pulumi/" + repo + "/releases/download/v%[1]s/%[2]s",
		archive: func(version, goos, arch string) string {
			return name + "-v" + version + "-" + goos + "-" + arch + ".tar.gz"
		},
		pinned:        pinned,
		parseLatest:   nil,
		checksums:     nil,
		LatestURL:     "",
		versionsEnv:   "",
		archiveBinary: nil,
		defaults:      nil,
		journal:       nil,
	}

	file := tool.archive(version, runtime.GOOS, runtime.GOARCH)
	if _, ok := tool.pinned[file]; !ok {
		return "", fmt.Errorf("%w: %s", ErrNoChecksum, file)
	}

	plugins := f.pluginFetcher()
	if _, err := plugins.Install(ctx, tool, version); err != nil {
		return "", fmt.Errorf("fetch %s: %w", file, err)
	}

	// The CLI runs in the directory of its project, so --file needs an absolute
	// path.
	archive, err := filepath.Abs(filepath.Join(plugins.CacheDir, file))
	if err != nil {
		return "", fmt.Errorf("find %s: %w", file, err)
	}

	return archive, nil
}
