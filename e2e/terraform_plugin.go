//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
)

// TerraformPluginVersion pins both the YAML invoke and the provider installed
// in each isolated Pulumi home of TestOutputReadPaths.
const TerraformPluginVersion = "6.0.2"

// TerraformPlugin returns the verified archive for pulumi plugin install.
// The cross-tool test runs on Linux. The sums are from the v6.0.2 release
// of pulumi/pulumi-terraform. Never look up a missing sum at run time.
func (f *Fetcher) TerraformPlugin(ctx context.Context) (string, error) {
	tool := Tool{
		Name:       "pulumi-resource-terraform",
		binary:     "pulumi-resource-terraform",
		ReleaseURL: "https://github.com/pulumi/pulumi-terraform/releases/download/v%[1]s/%[2]s",
		archive: func(version, goos, arch string) string {
			return "pulumi-resource-terraform-v" + version + "-" + goos + "-" + arch + ".tar.gz"
		},
		pinned: map[string]string{
			"pulumi-resource-terraform-v6.0.2-linux-amd64.tar.gz": "50be82256af2eb0efa71267c4614ae564f9c6b9f1cc6ab0905ca7b0e984cfcda",
			"pulumi-resource-terraform-v6.0.2-linux-arm64.tar.gz": "1fe9a1904fc6ba3471277caad39da2ff170a7d3a88d2a5cc3ebc053a109476cb",
		},
		parseLatest:   nil,
		checksums:     nil,
		LatestURL:     "",
		versionsEnv:   "",
		archiveBinary: nil,
		defaults:      nil,
		journal:       nil,
	}
	file := tool.archive(TerraformPluginVersion, runtime.GOOS, runtime.GOARCH)
	if _, ok := tool.pinned[file]; !ok {
		return "", fmt.Errorf("%w: %s", ErrNoChecksum, file)
	}
	if _, err := f.Install(ctx, tool, TerraformPluginVersion); err != nil {
		return "", fmt.Errorf("fetch %s: %w", file, err)
	}
	return filepath.Join(f.CacheDir, file), nil
}
