package cli

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/servertext"
)

// TestInventoryErrorRemovesTheTokenWithoutTheTransport gives a hostile answer
// directly to the reader of an error answer, as if the transport failed to
// remove the token.
func TestInventoryErrorRemovesTheTokenWithoutTheTransport(t *testing.T) {
	const fakeToken = "fake-token-for-tests"

	t.Setenv("DUSTPAN_ADMIN_TOKEN", fakeToken)
	t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", "")

	const (
		removed = servertext.Removed
		status  = "400 bad " + removed
	)

	for name, tc := range map[string]struct{ body, want string }{
		"message": {`{"message":"bad ` + fakeToken + `, req-0123"}`, status + ": bad " + removed + ", req-0123"},
		"code":    {`{"errorCode":"` + fakeToken + `","message":"bad"}`, status + ": " + removed + ": bad"},
		"text":    {"bad " + fakeToken, status + ": bad " + removed},
	} {
		t.Run(name, func(t *testing.T) {
			resp := &http.Response{
				Status: "400 bad " + fakeToken, StatusCode: http.StatusBadRequest,
				Body: io.NopCloser(strings.NewReader(tc.body)),
			}

			if got := decodeInventoryError(resp); got != tc.want {
				t.Errorf("decodeInventoryError = %q, want %q", got, tc.want)
			}
		})
	}
}
