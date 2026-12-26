package server

import (
	"fmt"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestClassifyRequestUnauthenticated checks the code of each 401 that a handler
// answers from an error: a session that ended by time has its own code, and the
// message never says why another caller is refused.
func TestClassifyRequestUnauthenticated(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err  error
		code string
	}{
		"no credential":            {identity.ErrUnauthenticated, errcode.AuthUnauthenticated},
		"a wrapped refusal":        {fmt.Errorf("token x: %w", identity.ErrUnauthenticated), errcode.AuthUnauthenticated},
		"a session that timed out": {fmt.Errorf("read: %w", sessionauth.ErrEndedByTime), errcode.SessionEndedByTime},
	} {
		f, ok := classifyRequest(tc.err)
		if !ok || f.status != http.StatusUnauthorized || f.message != "unauthenticated" || f.code != tc.code {
			t.Errorf("%s: %+v, %t; want a 401 with the code %s", name, f, ok, tc.code)
		}
	}

	if f, ok := classifyRequest(http.ErrBodyNotAllowed); ok {
		t.Errorf("an unknown error gives %+v, want no answer", f)
	}
}
