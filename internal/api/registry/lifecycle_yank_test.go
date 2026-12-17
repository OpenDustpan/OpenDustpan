package registry_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// TestRegistryYankRefusedForOpenTofu sends a yank of a provider and of a
// module version to the route. Each answers 422 with the code
// registry.yank-unsupported and writes one denied entry with the reason of the
// handler. The versions do not exist, so the service is not needed to refuse:
// when the check of the handler is removed, the entry has the reason of the
// service, and the test fails.
func TestRegistryYankRefusedForOpenTofu(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		base + "/releases/provider/" + providerName + "/" + providerVersion + "/yank",
		base + "/releases/module/vpc/" + providerVersion + "/yank?system=aws",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			got := f.call(t, "admin", http.MethodPost, path, []byte(`{"reason":"bad default"}`))
			wantCode(t, "yank", got, http.StatusUnprocessableEntity)

			if !strings.Contains(got.body, "registry.yank-unsupported") {
				t.Fatalf("yank answer: %s", got.body)
			}

			reasons := deniedManageReasons(t, f)
			if len(reasons) != 1 || !strings.Contains(reasons[0], "at the API boundary") {
				t.Fatalf("denied entries = %q, want one entry of the handler", reasons)
			}
		})
	}
}

// deniedManageReasons returns the reasons of the denied registry:manage
// entries of the namespace acme.
func deniedManageReasons(t *testing.T, f fixture) []string {
	t.Helper()

	page, err := f.store.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var reasons []string

	for i := range page.Entries {
		if e := page.Entries[i]; e.Outcome == audit.OutcomeDenied && e.Action == "registry:manage" {
			reasons = append(reasons, e.Reason)
		}
	}

	return reasons
}
