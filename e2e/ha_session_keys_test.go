//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// haSessionKeys reads the session key ring on each instance of one database:
// the first start wrote the ring, each other instance read it, so each one
// lists the same key IDs and the period of 30 days. The settings resource
// answers 200 on each instance with the same token.
func haSessionKeys(t *testing.T, env *e2e.Env) {
	t.Helper()

	cluster := env.HA(t)

	var want []string

	for i := range cluster.Size() {
		status, body, err := env.InstanceRequest(t.Context(), i, http.MethodGet, sessionKeysPath, "")
		if err != nil || status != http.StatusOK {
			t.Fatalf("instance %d: GET %s = %d, %v (%s)", i, sessionKeysPath, status, err, body)
		}

		var doc ringDoc
		if decodeErr := json.Unmarshal([]byte(body), &doc); decodeErr != nil {
			t.Fatalf("instance %d: decode the ring %q: %v", i, body, decodeErr)
		}

		if doc.Rotation.PeriodDays != 30 {
			t.Fatalf("instance %d: periodDays = %d, want 30", i, doc.Rotation.PeriodDays)
		}

		ids := keyIDs(doc)
		slices.Sort(ids)

		if i == 0 {
			want = ids
		} else if !slices.Equal(ids, want) {
			t.Fatalf("instance %d lists the key IDs %v, instance 0 lists %v", i, ids, want)
		}

		status, body, err = env.InstanceRequest(t.Context(), i, http.MethodGet, "/api/dustpan/v1/settings", "")
		if err != nil || status != http.StatusOK {
			t.Fatalf("instance %d: GET settings = %d, %v (%s)", i, status, err, body)
		}
	}
}
