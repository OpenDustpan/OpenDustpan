package gitwire_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/gitwire"
)

// lateAnswer is a transport that answers only after the end of the request,
// with an answer that is not one of a Git host. A Git host can do this when
// its last bytes arrive at the moment when a limit ends the request.
type lateAnswer struct{ status int }

func (l lateAnswer) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()

	resp := new(http.Response)
	resp.StatusCode, resp.Request = l.status, req
	resp.Header, resp.Body = http.Header{}, io.NopCloser(strings.NewReader(""))

	return resp, nil
}

// TestLateAnswerIsNotTheCause checks that the limit that ended a request is
// the error of the fetch, also when an answer arrives after it. The caller
// tries again after a limit, and never after a refused answer.
func TestLateAnswerIsNotTheCause(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusFound} {
		for _, tc := range []struct {
			name        string
			idle, limit time.Duration
			want        error
		}{
			{"the idle time", time.Millisecond, time.Minute, gitwire.ErrStalled},
			{"the deadline of the caller", time.Minute, time.Millisecond, context.DeadlineExceeded},
		} {
			t.Run(tc.name+" "+http.StatusText(status), func(t *testing.T) {
				t.Parallel()

				client, err := gitwire.NewClient(clientOf(lateAnswer{status: status}), tc.idle)
				if err != nil {
					t.Fatalf("new client: %v", err)
				}

				ctx, cancel := context.WithTimeout(t.Context(), tc.limit)
				defer cancel()

				_, err = client.Fetch(ctx, gitwire.Request{
					Repository: fakeRepo, Commit: commitOf(gitwire.SHA1), Format: gitwire.SHA1, Credential: nil,
					MaxPack: defaultMaxPack,
				}, io.Discard)
				assertClass(t, err, tc.want)
			})
		}
	}
}
