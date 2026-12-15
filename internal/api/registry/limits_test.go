package registry_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
)

func TestLimits_showsEffectiveValues(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	got := f.do(t, request{token: "reader", method: http.MethodGet, target: base + "/limits", body: nil, headers: nil})
	type quantity struct {
		Value int64  `json:"value"`
		Unit  string `json:"unit"`
	}
	want := map[string]quantity{"request": {maxUpload, "bytes"}, "unpacked": {64 << 20, "bytes"}, "files": {1024, "files"}, "file": {16 << 20, "bytes"}, "expansion": {100, "ratio"}, "manifest": {64 << 10, "bytes"}}
	var limits map[string]quantity
	if got.code != http.StatusOK || json.Unmarshal([]byte(got.body), &limits) != nil || !maps.Equal(limits, want) {
		t.Fatalf("limits: %d %s, want 200 %v", got.code, got.body, want)
	}
}
