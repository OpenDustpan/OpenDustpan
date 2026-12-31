//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package inventory_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestRestoreUnitUnderChangeHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		tool, id string
		cause    error
	}{
		{"pulumi", "stk-1", stack.ErrUpdateConflict},
		{"opentofu", "ws-1", workspace.ErrLocked},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()
			entries := seededDeleted().entries
			entries[0] = deletedEntry(tc.tool, "private", tc.id, 30)
			authz := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionJobRead: true}}
			held := &changehold.HeldError{
				Noun:      "private",
				Name:      "private",
				Namespace: "acme",
				UnitID:    tc.id,
				Job:       "job-private",
				Running:   false,
			}
			cause := fmt.Errorf("private backend: %w: %w", tc.cause, held)
			f := newDeletedFixture(t, entries, authz, cause)
			path := "/api/inventory/deleted-units/" + tc.tool + "/" + tc.id + "/restore?organization=acme"
			rec := f.serve(t, http.MethodPost, path, `{"name":"private-new"}`)
			checkRestoreHold(t, rec, tc.id)
		})
	}
}

func checkRestoreHold(t *testing.T, rec *httptest.ResponseRecorder, id string) {
	t.Helper()
	var got struct {
		Code      int               `json:"code"`
		ErrorCode string            `json:"errorCode"`
		ErrorArgs map[string]string `json:"errorArgs"`
		Message   string            `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusConflict || got.Code != rec.Code || got.ErrorCode != "change-hold.held" {
		t.Fatalf("restore got %d %s", rec.Code, rec.Body)
	}
	if got.ErrorArgs["namespace"] != "acme" || got.ErrorArgs["unit"] != id || len(got.ErrorArgs) != 2 {
		t.Fatalf("unexpected arguments %v", got.ErrorArgs)
	}
	command := "opendustpan units release-hold --namespace acme " + id + " --reason TEXT --deleted-at TIME"
	if !strings.Contains(got.Message, command) || strings.Contains(rec.Body.String(), "private") {
		t.Fatalf("wrong hold detail %s", rec.Body)
	}
}

func TestRestoreUnitHoldTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, id, ns string
		want         int
	}{
		{"live writer", seededUnitID, "acme", http.StatusConflict},
		{"different unit", "stk-private", "acme", http.StatusNotFound},
		{"different namespace", seededUnitID, "private", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held := &changehold.HeldError{
				Noun:      "Stack",
				Name:      "web/prod",
				Namespace: tc.ns,
				UnitID:    tc.id,
				Job:       "job-private",
				Running:   true,
			}
			f := newDeletedFixture(
				t,
				seededDeleted().entries,
				selectiveAuthorizer{deny: map[identity.Action]bool{}},
				held,
			)
			rec := f.serve(t, http.MethodPost, restoreTarget, "{}")
			body := rec.Body.String()
			if rec.Code != tc.want || strings.Contains(body, "private") || strings.Contains(body, "release-hold") {
				t.Fatalf("restore got %d %s", rec.Code, body)
			}
			if tc.want == http.StatusConflict && !strings.Contains(body, "Wait for the job") {
				t.Fatalf("missing wait advice in %s", body)
			}
		})
	}
}
