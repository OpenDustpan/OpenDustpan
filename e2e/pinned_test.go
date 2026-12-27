//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"os"
	"slices"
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

	if err := e2e.FetchPinned(ctx, http.DefaultClient, cacheDir(t)); err != nil {
		t.Fatalf("fetch the pinned CLIs: %v", err)
	}
}

// Each version that a job of CI can select is in the filled cache.
func TestPinnedVersionsCoverTheMatrix(t *testing.T) {
	t.Parallel()

	for _, tool := range []e2e.Tool{e2e.Pulumi(), e2e.OpenTofu(), e2e.Terragrunt()} {
		got := tool.PinnedVersions()
		if len(got) == 0 {
			t.Errorf("%s: no pinned version", tool.Name)
		}

		for _, selector := range []string{e2e.Pinned, e2e.Journal} {
			for _, version := range e2e.ExpandVersions(tool, selector) {
				if !slices.Contains(got, version) {
					t.Errorf("%s: pinned versions %v do not hold %s of %q", tool.Name, got, version, selector)
				}
			}
		}

		for _, version := range got {
			name, err := tool.ArchiveName(version)
			if err != nil {
				t.Skipf("unsupported platform: %v", err)
			}

			if _, ok := e2e.PinnedSums(tool)[name]; !ok {
				t.Errorf("%s has no pinned sum", name)
			}
		}
	}
}
