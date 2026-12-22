package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/localuser"
)

// TestFactorErrorOfTheDemoPerson proves that the refusal of the demo person is
// a coded answer and not an internal error.
func TestFactorErrorOfTheDemoPerson(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)

	err := new(Handler).factorError(r, fmt.Errorf("enroll: %w", localuser.ErrDemoFixed))

	coded, ok := errors.AsType[*codedError](err)
	if !ok || coded.status != http.StatusConflict || coded.code != errcode.LocalUserDemoFixed {
		t.Fatalf("answer = %v, want 409 %s", err, errcode.LocalUserDemoFixed)
	}
}
