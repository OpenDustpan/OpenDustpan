//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
)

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
// matches its sum needs no request. A CI job that saves the cache after this saves
// all archives and not only those that its own tests use.
func FetchPinned(ctx context.Context, client *http.Client, cache string) error {
	fetcher := newFetcher(client, cache)

	for _, newTool := range []func() Tool{Pulumi, OpenTofu, Terragrunt} {
		if err := fetchPinnedTool(ctx, fetcher, newTool()); err != nil {
			return err
		}
	}

	// The tests with this plugin run on Linux only, and it has pinned sums for
	// Linux only.
	if runtime.GOOS != "darwin" {
		if _, err := fetcher.TerraformPlugin(ctx); err != nil {
			return fmt.Errorf("fetch the terraform plugin: %w", err)
		}
	}

	mirror := &ProviderMirror{Client: client, CacheDir: cache, ReleaseURL: "", Pins: nil, fetcher: fetcher}
	if err := mirror.Fill(ctx); err != nil {
		return fmt.Errorf("fill the provider mirror: %w", err)
	}

	return nil
}

// fetchPinnedTool fetches each pinned version of tool, and the YAML plugin for
// a version of the Pulumi CLI that does not ship it.
func fetchPinnedTool(ctx context.Context, fetcher *Fetcher, tool Tool) error {
	for _, version := range tool.PinnedVersions() {
		cli, err := fetcher.Install(ctx, tool, version)
		if err != nil {
			return fmt.Errorf("fetch %s %s: %w", tool.Name, version, err)
		}

		if tool.Name != ToolPulumi {
			continue
		}

		if _, err := fetcher.YAMLPlugin(ctx, cli); err != nil {
			return fmt.Errorf("fetch the YAML plugin for %s: %w", version, err)
		}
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
		plugins:    nil,
	}
}
