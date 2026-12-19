package profile

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestTagOfRefusesHostileNames sends hostile tag names straight to the check
// of the path value, as if the service did not check them.
func TestTagOfRefusesHostileNames(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{
		"", "Stable", "1st", "-x", ".x", "a/b", "a b", "a\x00b", "a\nb", "ä", strings.Repeat("a", 64), "../x",
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue("tag", raw)

		if _, err := tagOf(r); !errors.Is(err, profile.ErrInvalid) {
			t.Errorf("tagOf(%q) = %v, want ErrInvalid", raw, err)
		}
	}

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	r.SetPathValue("tag", "release-1.2_rc")

	if got, err := tagOf(r); err != nil || got != "release-1.2_rc" {
		t.Errorf("tagOf(release-1.2_rc) = %q, %v", got, err)
	}
}
