package gitwire_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/gitwire"
)

// lateAnswer is a transport that answers the requests of one method only
// after the end of the request, with an answer that is not one of a Git host.
// A Git host can do this when its last bytes arrive at the moment when a limit
// ends the request. next answers the other requests.
type lateAnswer struct {
	next   http.RoundTripper
	method string
	status int
}

func (l lateAnswer) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != l.method {
		resp, err := l.next.RoundTrip(req)
		if err != nil {
			return nil, fmt.Errorf("answer in time: %w", err)
		}

		return resp, nil
	}

	<-req.Context().Done()

	resp := new(http.Response)
	resp.StatusCode, resp.Request = l.status, req
	resp.Header, resp.Body = http.Header{}, io.NopCloser(strings.NewReader(""))

	return resp, nil
}

// TestLateAnswerIsNotTheCause checks that the limit that ended a request is
// the error of the fetch, also when an answer arrives after it. The caller
// tries again after a limit, and never after a refused answer. A late redirect
// stays a refusal, because the caller writes its audit entry.
func TestLateAnswerIsNotTheCause(t *testing.T) {
	t.Parallel()

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusFound} {
			for _, end := range []lateEnd{
				{"idle time", 50 * time.Millisecond, time.Minute, gitwire.ErrStalled},
				{"deadline of the caller", time.Minute, 50 * time.Millisecond, context.DeadlineExceeded},
			} {
				t.Run(fmt.Sprintf("%s %d %s", method, status, end.name), func(t *testing.T) {
					t.Parallel()

					fetchLate(t, method, status, end)
				})
			}
		}
	}
}

// lateEnd is the limit that ends the request of a case.
type lateEnd struct {
	name        string
	idle, limit time.Duration
	want        error
}

// fetchLate fetches with a late answer to method, after the end of the request
// by end.
func fetchLate(t *testing.T, method string, status int, end lateEnd) {
	t.Helper()

	want := end.want
	if status == http.StatusFound {
		want = gitwire.ErrRedirect
	}

	client, err := gitwire.NewClient(clientOf(lateAnswer{
		next: newFakeDoer(advertFor(gitwire.SHA1), ""), method: method, status: status,
	}), end.idle)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), end.limit)
	defer cancel()

	_, err = client.Fetch(ctx, gitwire.Request{
		Repository: fakeRepo, Commit: commitOf(gitwire.SHA1), Format: gitwire.SHA1, Credential: nil,
		MaxPack: defaultMaxPack,
	}, io.Discard)
	assertClass(t, err, want)

	// The late answer must be the one to method, or the case proves nothing.
	if !strings.Contains(err.Error(), method+" ") {
		t.Errorf("Fetch = %v, want the error of the %s request", err, method)
	}
}
