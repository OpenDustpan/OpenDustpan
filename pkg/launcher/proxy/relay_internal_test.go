package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// endingBody gives its text and then err.
type endingBody struct {
	r   io.Reader
	err error
}

func (b endingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if errors.Is(err, io.EOF) {
		err = b.err
	}

	return n, err
}

func (endingBody) Close() error { return nil }

// relayed runs relay over an answer with the length size and the body, with the reader that
// exchange gives an answer with no scan, and
// returns the reason of its record and whether it aborted the handler. The end of
// ctx is the end of the request of the client.
func relayed(ctx context.Context, t *testing.T, size int64, body endingBody) (Reason, bool) {
	t.Helper()

	var (
		resp http.Response
		rec  Record
	)

	_, moves := watch(ctx, time.Minute)
	defer moves.stop()

	resp.StatusCode, resp.ContentLength, resp.Body = http.StatusOK, size, moves.answer(body, size)

	w := &statusWriter{ResponseWriter: httptest.NewRecorder(), status: 0, n: 0}
	aborted := false

	func() {
		defer func() { aborted = recover() != nil }()

		relay(w, &resp, nil, &rec, moves)
	}()

	return rec.Reason, aborted
}

// TestRelayOfAWholeAnswer checks the record of an answer whose client leaves at
// the last byte: the read of the host then ends with the end of the request.
//
// Guard under test: the check of the length in answerReader.
func TestRelayOfAWholeAnswer(t *testing.T) {
	t.Parallel()

	const text = "0123456789"

	tests := []struct {
		name       string
		size       int64
		err        error
		left       bool
		wantReason Reason
	}{
		{"the body ends", int64(len(text)), io.EOF, false, ReasonNone},
		{"the client leaves at the last byte", int64(len(text)), context.Canceled, true, ReasonNone},
		{"the client leaves before the last byte", int64(len(text)) + 1, context.Canceled, true, ReasonUpstreamFailed},
		{"the length is not known", -1, context.Canceled, true, ReasonUpstreamFailed},
		{"the host fails after the last byte", int64(len(text)), io.ErrUnexpectedEOF, false, ReasonUpstreamFailed},
		{"the scan finds the credential", int64(len(text)), ErrAuthInResponse, true, ReasonAuthInResponse},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, leave := context.WithCancel(t.Context())
			defer leave()

			if tc.left {
				leave()
			}

			reason, aborted := relayed(ctx, t, tc.size, endingBody{r: strings.NewReader(text), err: tc.err})
			if reason != tc.wantReason || aborted != (tc.wantReason != ReasonNone) {
				t.Errorf("reason = %q, aborted = %t; want %q", reason, aborted, tc.wantReason)
			}
		})
	}
}
