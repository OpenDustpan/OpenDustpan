package inventory_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestJobTokenChangesNoManualLock sends each change of a manual lock with the job
// token of alice, who holds the lock of unit 1. The authorizer allows every
// action, so only the lock service refuses. Each refusal writes one denied
// entry, and the lock of alice stays the only lock.
func TestJobTokenChangesNoManualLock(t *testing.T) {
	t.Parallel()

	single := func(i int) string { return "/api/inventory/unit-lock?unit=" + bulkUnitRef(i) }

	for _, tc := range []struct {
		name, method, path, body string
		want                     func(*testing.T, *httptest.ResponseRecorder)
	}{
		{"lock", http.MethodPut, single(2), `{"reason":"x"}`, wantForbiddenAnswer},
		{"unlock", http.MethodDelete, single(1), "", wantForbiddenAnswer},
		{"force-unlock", http.MethodPost, "/api/inventory/unit-lock/force-unlock?unit=" + bulkUnitRef(1), "", wantForbiddenAnswer},
		{"bulk lock", http.MethodPost, bulkLockPath, bulkLockBody(bulkReason, bulkUnitID(2)), wantForbiddenItem},
		{"bulk unlock", http.MethodPost, bulkUnlockPath, bulkUnlockBody(bulkUnitID(1)), wantForbiddenItem},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newBulkFixture(t, plainAuthz(), 3)
			bulkAnswerOf(t, f.post(t, "alice", bulkLockPath, bulkLockBody(bulkReason, bulkUnitID(1))))

			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "token job-of-alice-token")

			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)

			tc.want(t, rec)

			if n := len(f.audit.denied()); n != 1 {
				t.Errorf("denied audit entries = %d, want 1", n)
			}

			if _, err := f.store.GetLock(t.Context(), mustUnit(t, 1)); err != nil || f.held() != 1 {
				t.Errorf("locks = %d, %v, want only the lock of alice", f.held(), err)
			}
		})
	}
}

// wantForbiddenAnswer checks that a single call gets the answer 403.
func wantForbiddenAnswer(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	if rec.Code != http.StatusForbidden {
		t.Fatalf("answer = %d %s, want 403", rec.Code, rec.Body.String())
	}
}

// wantForbiddenItem checks that the first item of a bulk call gets the result 403.
func wantForbiddenItem(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	got := bulkAnswerOf(t, rec)
	if got.Results[0].Error == nil {
		t.Fatalf("result = %+v, want a refusal", got.Results[0])
	}

	wantError(t, &got.Results[0], http.StatusForbidden, got.Results[0].Error.ErrorCode)
}
