//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package tofuhttp_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestChangeHoldLockInfo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		token   string
		running bool
		showJob bool
	}{
		{adminToken, false, true},
		{adminToken, true, true},
		{userToken, false, false},
		{jobToken, false, false},
	} {
		units := newFakeUnits(true)
		units.lockErr = fmt.Errorf("private: %w: %w", workspace.ErrLocked, &changehold.HeldError{
			Noun: "Workspace", Name: "net", Namespace: "acme", UnitID: "ws-1", Job: "job-hidden", Running: tc.running,
		})
		units.writeErr = units.lockErr
		h := newTestHandler(t, units)
		for method, body := range map[string]string{
			"LOCK":          lockBody(lockOne, "ci"),
			http.MethodPost: `{"serial":1,"lineage":"l","resources":[]}`,
		} {
			if method == http.MethodPost && tc.token == jobToken {
				continue
			}
			rec := do(h, method, unitPath, body, bearer(tc.token))
			const command = "opendustpan units release-hold --namespace acme ws-1 --reason TEXT"
			text := rec.Body.String()
			var info map[string]string
			if rec.Code != http.StatusLocked || json.Unmarshal(rec.Body.Bytes(), &info) != nil ||
				strings.Contains(text, "private") || strings.Contains(text, "job-hidden") != tc.showJob ||
				strings.Contains(info["Info"], command) == tc.running ||
				strings.Contains(info["Info"], "Wait for the end") != tc.running {
				t.Fatalf("%s: %d %s", method, rec.Code, rec.Body.String())
			}
		}
	}
}
