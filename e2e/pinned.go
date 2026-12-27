//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
)

// PluginCacheDir returns the directory of the plugin archives in the cache
// directory cache.
func PluginCacheDir(cache string) string {
	return filepath.Join(cache, "pulumi-plugins")
}

// PinnedVersions returns each version of t that the suite can select without
// a request for the newest release: the default versions and the versions of
// the journal tests.
func (t Tool) PinnedVersions() []string {
	versions := slices.Concat(t.expandVersions(Pinned), t.expandVersions(Journal))
	slices.Sort(versions)

	return slices.Compact(versions)
}

// FetchPinned puts each pinned archive of the suite into the cache directory
// cache: the CLIs, the providers and the plugins. An archive that is there and
// matches its sum needs no request. CI saves the cache after this, so that a
// cache entry holds all archives and not only those of one job.
func FetchPinned(ctx context.Context, client *http.Client, cache string) error {
	fetcher := newFetcher(client, cache)
	plugins := newFetcher(client, PluginCacheDir(cache))

	for _, newTool := range []func() Tool{Pulumi, OpenTofu, Terragrunt} {
		tool := newTool()

		for _, version := range tool.PinnedVersions() {
			cli, err := fetcher.Install(ctx, tool, version)
			if err != nil {
				return fmt.Errorf("fetch %s %s: %w", tool.Name, version, err)
			}

			if tool.Name != ToolPulumi {
				continue
			}

			if _, err := plugins.YAMLPlugin(ctx, cli); err != nil {
				return fmt.Errorf("fetch the YAML plugin for %s: %w", version, err)
			}
		}
	}

	if _, err := plugins.TerraformPlugin(ctx); err != nil {
		return fmt.Errorf("fetch the terraform plugin: %w", err)
	}

	mirror := &ProviderMirror{Client: client, CacheDir: cache, ReleaseURL: "", Pins: nil, fetcher: fetcher}
	if err := mirror.Fill(ctx); err != nil {
		return fmt.Errorf("fill the provider mirror: %w", err)
	}

	return nil
}

func newFetcher(client *http.Client, cache string) *Fetcher {
	return &Fetcher{
		Client:     client,
		CacheDir:   cache,
		mu:         sync.Mutex{},
		checked:    nil,
		failed:     nil,
		checks:     atomic.Int64{},
		beforeLock: nil,
		pause:      nil,
	}
}
