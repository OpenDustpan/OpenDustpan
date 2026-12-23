package session_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/session"
)

// streamServer is a fakeServer that sends one part of a source and then ends with err.
type streamServer struct {
	*fakeServer

	err error
}

// Download implements session.Downloader.
func (s *streamServer) Download(
	_ context.Context, _ *session.Request, w io.Writer, _ int64,
) (*session.Download, error) {
	if _, err := io.WriteString(w, "PACK"); err != nil {
		return nil, fmt.Errorf("copy the body: %w", err)
	}

	return &session.Download{
		Response: session.Response{Status: 200, Body: nil, RetryAfter: 0},
		Header:   func(string) string { return "" }, Written: 4,
	}, s.err
}

// errFull is the error of a writer on a full disk.
var errFull = errors.New("no space left")

// brokenWriter writes n bytes of each call and returns err.
type brokenWriter struct {
	n   int
	err error
}

func (b brokenWriter) Write([]byte) (int, error) { return b.n, b.err }

// TestSourceWriteError proves that a source that the launcher cannot keep is not an error
// of the server, so that no retry follows.
func TestSourceWriteError(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		w    io.Writer
		want error
		not  error
	}{
		{"a full disk", brokenWriter{n: 0, err: errFull}, session.ErrWrite, session.ErrUnavailable},
		{"a short write", brokenWriter{n: 1, err: nil}, session.ErrWrite, session.ErrUnavailable},
		{"a broken connection", io.Discard, session.ErrUnavailable, session.ErrWrite},
	} {
		f := newFake(t, opened(t, nil))
		c := client(f)
		c.Transport = &streamServer{fakeServer: f, err: errReset}

		sess, err := session.Open(t.Context(), c, handoff)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}

		if _, err = sess.GetSource(t.Context(), tc.w, 100); !errors.Is(err, tc.want) || errors.Is(err, tc.not) {
			t.Errorf("%s: GetSource = %v, want %v and not %v", tc.name, err, tc.want, tc.not)
		}
	}
}
