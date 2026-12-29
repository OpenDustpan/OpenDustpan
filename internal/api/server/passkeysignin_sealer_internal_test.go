// This test stays in package server: a handler with no sealer mounts no route
// of the passkey sign-in, so only a direct call reaches the check of the two
// handlers alone.

package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/identity"
)

// unusedPasskeys fails the test when a handler reaches the service.
type unusedPasskeys struct {
	t *testing.T
}

func (u unusedPasskeys) BeginSignIn(context.Context, mfasvc.Actor) (mfasvc.SignInStart, error) {
	u.t.Error("the start reached the service with no sealer")

	var none mfasvc.SignInStart

	return none, errPasskeySignInFailed
}

func (u unusedPasskeys) FinishSignIn(
	context.Context, mfasvc.Actor, signinchallenge.Claims, []byte,
) (mfasvc.SignedIn, error) {
	u.t.Error("the end reached the service with no sealer")

	var none mfasvc.SignedIn

	return none, errPasskeySignInFailed
}

// TestPasskeySignInHandlersNeedASealer calls each handler with no sealer. It
// answers 503 before it reads the request, and sets no cookie.
func TestPasskeySignInHandlersNeedASealer(t *testing.T) {
	t.Parallel()

	h := new(Handler)
	h.logger = slog.New(slog.DiscardHandler)
	h.signIn = new(signInState)
	h.signIn.passkeySignIn = unusedPasskeys{t: t}
	h.signIn.service = new(signinsvc.Service)

	for name, serve := range map[string]func(
		http.ResponseWriter, *http.Request, identity.Principal, identity.Object,
	){"start": h.beginPasskeySignIn, "end": h.finishPasskeySignIn} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// Without the check, the handler goes on to a part that is not set.
			defer func() {
				if v := recover(); v != nil {
					t.Errorf("the handler went on with no sealer: %v", v)
				}
			}()

			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader("{}"))

			var nobody identity.Principal

			serve(rec, req, nobody, identity.ServerObject())

			if rec.Code != http.StatusServiceUnavailable || len(rec.Result().Cookies()) != 0 {
				t.Fatalf("answer = %d with cookies %v, want 503 and none", rec.Code, rec.Result().Cookies())
			}
		})
	}
}
