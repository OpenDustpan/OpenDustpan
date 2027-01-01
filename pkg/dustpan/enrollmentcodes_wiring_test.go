package dustpan_test

import (
	"net/http"
	"testing"
)

// TestEnrollmentCodeRoutesAreWired proves that a server with the SQLite store
// and its settings mounts the routes of the enrollment codes, and that an
// access token cannot issue one.
func TestEnrollmentCodeRoutesAreWired(t *testing.T) {
	t.Parallel()

	s := newMFAServer(t)
	target := "/api/dustpan/v1/principals/" + s.person + "/enrollment-codes"

	shown := s.do(t, http.MethodGet, target, "", administrator())
	wantAnswer(t, "status", shown, http.StatusNotFound, "mfa.enrollment-code-not-found")

	issued := s.do(t, http.MethodPost, target, `{"reason":"new laptop"}`, administrator())
	wantAnswer(t, "issue with a token", issued, http.StatusForbidden, "mfa.fresh-step-required")

	s.set(t, `{"mfa.enrollmentCodeLife":"10m"}`)
}
