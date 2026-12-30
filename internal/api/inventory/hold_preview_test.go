package inventory_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/identity"
)

type previewStore struct {
	calls int
}

func (s *previewStore) ReleaseOpenings(
	_ context.Context,
	target changeholdsvc.PreviewTarget,
) ([]changeholdsvc.ReleaseOpening, error) {
	s.calls++
	unit, owner, err := target.Resolve()
	if err != nil || unit.UnitID() != "ws-1" || owner == "" || target.Fence().FailoverVersion != 1 {
		return nil, changehold.ErrInvalid
	}
	return []changeholdsvc.ReleaseOpening{
		{Job: "job-private", Reason: changehold.OpenRestored, OpenedAt: time.Unix(1, 0)},
	}, nil
}

func TestHoldPreviewRequiresJobReadAndReleaseAuthority(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		deny identity.Action
		want int
	}{
		{"allowed", "", http.StatusOK},
		{"namespace", identity.ActionNamespaceRead, http.StatusNotFound},
		{"unit", identity.ActionUnitRead, http.StatusNotFound},
		{"job", identity.ActionJobRead, http.StatusNotFound},
		{"forced", identity.ActionUnitWriteForced, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := newTestAudit()
			h := newReleaseHandler(t, wrongIDReader{Reader: nil, row: releaseUnit()}, tc.deny, log)
			var store previewStore
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			req.Header.Set("Authorization", "Bearer test-token")
			req.SetPathValue("namespace", "acme")
			req.SetPathValue("unit_id", "ws-1")
			rec := httptest.NewRecorder()
			h.HoldPreviewHandler(&store, log)(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d", rec.Code, tc.want)
			}
			checkPreviewBody(t, rec, store.calls, tc.want, "")
		})
	}
}

func checkPreviewBody(t *testing.T, rec *httptest.ResponseRecorder, calls, wantStatus int, deletedAt string) {
	t.Helper()
	body := rec.Body.String()
	if wantStatus != http.StatusOK {
		if calls != 0 || strings.Contains(body, "job-private") {
			t.Fatal("denied request reached held job data")
		}
		return
	}
	want := `{"namespace":"acme","unit":"ws-1","changeHolds":[{"job":"job-private","reason":"restored","openedAt":"1970-01-01T00:00:01Z"}]}`
	if deletedAt != "" {
		want = `{"deletedAt":"` + deletedAt + `",` + want[1:]
	}
	if calls != 1 || strings.TrimSpace(body) != want || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("preview %s, calls %d", body, calls)
	}
}
