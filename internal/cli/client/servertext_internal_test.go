package client

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/servertext"
)

// TestErrorAnswerRemovesTheTokenWithoutTheTransport gives a hostile answer
// directly to the reader of an error answer, as if the transport failed to
// remove the token.
func TestErrorAnswerRemovesTheTokenWithoutTheTransport(t *testing.T) {
	const fakeToken = "fake-token-for-tests"

	t.Setenv(AdminTokenEnvVar, fakeToken)
	t.Setenv(AdminTokenFileEnvVar, "")

	const status = "400 bad " + servertext.Removed

	for name, tc := range map[string]struct{ body, want string }{
		"JSON":     {`{"message":"bad Bearer ` + fakeToken + `\u001b, req-0123"}`, status + ": bad Bearer " + servertext.Removed + ", req-0123"},
		"text":     {"bad " + fakeToken + "\x1b, req-0123", status + ": bad " + servertext.Removed + ", req-0123"},
		"no body":  {"", status},
		"too long": {strings.Repeat("x", MaxClientBodyBytes+1), status},
	} {
		t.Run(name, func(t *testing.T) {
			resp := &http.Response{
				Status: "400 bad " + fakeToken, StatusCode: http.StatusBadRequest,
				Body: io.NopCloser(strings.NewReader(tc.body)),
			}

			if got := decodeErrorAnswer(resp); got != tc.want {
				t.Errorf("decodeErrorAnswer = %q, want %q", got, tc.want)
			}
		})
	}

	if got := answerMessage(http.StatusBadRequest, []byte(fakeToken)); strings.Contains(got, fakeToken) {
		t.Errorf("answerMessage = %q", got)
	}
}

// TestHealthHoldsNoToken asks a server that knows the token of the environment.
// The probe sends no token, so only the text layer can remove it.
func TestHealthHoldsNoToken(t *testing.T) {
	const fakeToken = "fake-token-for-tests"

	t.Setenv(AdminTokenEnvVar, fakeToken)
	t.Setenv(AdminTokenFileEnvVar, "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not ready "+fakeToken, http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	err := RunHealth(t.Context(), []string{"--listen", strings.TrimPrefix(srv.URL, "http://")}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "not ready "+servertext.Removed) {
		t.Errorf("error = %v, want no token", err)
	}
}
