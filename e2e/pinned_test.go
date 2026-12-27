//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"os"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestFetchPinnedCLIs fills the cache of the suite (make e2e-clis). It asks
// the release hosts for each archive that the cache does not hold.
func TestFetchPinnedCLIs(t *testing.T) {
	t.Parallel()

	if os.Getenv("E2E_FETCH_PINNED") != "1" {
		t.Skip("run make e2e-clis to fill the cache of the pinned CLIs")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*installLimit)
	defer cancel()

	// The kept connections to the release hosts are no leak.
	t.Cleanup(http.DefaultClient.CloseIdleConnections)

	if err := e2e.FetchPinned(ctx, http.DefaultClient, cacheDir(t)); err != nil {
		t.Fatalf("fetch the pinned CLIs: %v", err)
	}
}

// The fill makes no request for a checksum file, so each version needs a sum.
func TestPinnedVersionsHaveSums(t *testing.T) {
	t.Parallel()

	for _, tool := range []e2e.Tool{e2e.Pulumi(), e2e.OpenTofu(), e2e.Terragrunt()} {
		versions := tool.PinnedVersions()
		if len(versions) == 0 {
			t.Errorf("%s has no pinned version", tool.Name)
		}

		for _, version := range versions {
			name := e2e.ArchiveNameFor(tool, version, "linux", "amd64")
			if _, ok := e2e.PinnedSums(tool)[name]; !ok {
				t.Errorf("%s has no pinned sum", name)
			}
		}
	}
}
