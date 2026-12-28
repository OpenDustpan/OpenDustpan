package registry_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestLimits_Hostile(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const path = base + "/limits"
	for _, tc := range []struct {
		token, path string
		body        []byte
		status      int
	}{
		{"publisher", path, []byte("ignored"), 403},
		{"reader", path, []byte("{}"), 400},
		{"reader", path + "?x=1", nil, 400},
		{"reader", strings.Replace(path, "acme", "missing", 1), nil, 404},
		{"reader", strings.Replace(path, "acme", "hostile%3C", 1), nil, 404},
	} {
		got := f.call(t, tc.token, http.MethodGet, tc.path, tc.body)
		if got.code != tc.status || strings.Contains(got.body, "hostile") || strings.Contains(got.body, "unpacked") {
			t.Errorf("%s %s: %d %s, want %d", tc.token, tc.path, got.code, got.body, tc.status)
		}
		if tc.status == http.StatusForbidden &&
			(!strings.Contains(got.body, "registry:read") || !strings.Contains(got.body, `printf 'Authorization: token %s\\n' \"$TOKEN\" | curl -H @- \"$URL/`)) {
			t.Errorf("missing grant or retry command in %s", got.body)
		}
	}
}
