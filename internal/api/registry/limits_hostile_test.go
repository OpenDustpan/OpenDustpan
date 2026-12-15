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
		got := f.do(t, request{token: tc.token, method: http.MethodGet, target: tc.path, body: tc.body, headers: nil})
		if got.code != tc.status || strings.Contains(got.body, "hostile") || strings.Contains(got.body, "unpacked") || (tc.status == 403 && !strings.Contains(got.body, "registry:read")) {
			t.Errorf("%s %s: %d %s, want %d", tc.token, tc.path, got.code, got.body, tc.status)
		}
	}
}
