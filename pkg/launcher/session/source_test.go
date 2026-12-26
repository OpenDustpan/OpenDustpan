package session_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/session"
)

// sourceServer is a fakeServer that sends one part of a source and then ends with err.
type sourceServer struct {
	*fakeServer

	err error
}

// Download implements session.Downloader.
func (s *sourceServer) Download(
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
		c.Transport = &sourceServer{fakeServer: f, err: errReset}

		sess, err := session.Open(t.Context(), c, handoff)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}

		if _, err = sess.GetSource(t.Context(), tc.w, 100); !errors.Is(err, tc.want) || errors.Is(err, tc.not) {
			t.Errorf("%s: GetSource = %v, want %v and not %v", tc.name, err, tc.want, tc.not)
		}
	}
}

// quotingDownloader is a Downloader that gives resp or err.
type quotingDownloader struct {
	*fakeServer

	resp *session.Download
	err  error
}

// Download implements session.Downloader.
func (q *quotingDownloader) Download(
	context.Context, *session.Request, io.Writer, int64,
) (*session.Download, error) {
	return q.resp, q.err
}

// TestSourceErrorsQuoteNoAnswer checks the read of the source against a transport whose
// error quotes an answer, and against a refusal whose message quotes the request.
//
// Guards under test: failedCall in GetSource, and the Format method of SourceFailedError.
func TestSourceErrorsQuoteNoAnswer(t *testing.T) {
	t.Parallel()

	refused := func(code string) *session.Download {
		return &session.Download{
			Response: session.Response{
				Status:     409,
				Body:       []byte(`{"code":"` + code + `","message":"no code for ` + handoff + `"}`),
				RetryAfter: 0,
			},
			Header: func(string) string { return "" }, Written: 0,
		}
	}

	for name, tc := range map[string]struct {
		resp         *session.Download
		err          error
		want, reason string
	}{
		"no answer":    {nil, quotedError{handoff}, "/runner/v1/session/source", ""},
		"failed":       {refused("source-failed"), nil, "409 source-failed", "no code for " + handoff},
		"another code": {refused("conflict"), nil, "409 conflict", ""},
	} {
		f := newFake(t, opened(t, nil))
		c := client(f)
		c.Transport = &quotingDownloader{fakeServer: f, resp: tc.resp, err: tc.err}

		sess, err := session.Open(t.Context(), c, handoff)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}

		_, err = sess.GetSource(t.Context(), io.Discard, 100)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: GetSource = %v, want %q", name, err, tc.want)
		}

		wantNoToken(t, name, err)

		failed, ok := errors.AsType[*session.SourceFailedError](err)
		if ok != (tc.reason != "") {
			t.Fatalf("%s: GetSource = %T, want a failed source only with a reason", name, err)
		}

		if !ok {
			continue
		}

		wantNoToken(t, name, failed)

		if text := fmt.Sprintf("%#v", failed); strings.Contains(text, handoff) || failed.Reason() != tc.reason {
			t.Errorf("%s: the refusal is %s with the reason %q", name, text, failed.Reason())
		}
	}
}

// wantNoToken fails the test when a verb writes the token of the handoff.
func wantNoToken(t *testing.T, name string, err error) {
	t.Helper()

	for _, text := range []string{fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%q", err)} {
		if strings.Contains(text, handoff) {
			t.Errorf("%s: the error holds the token: %s", name, text)
		}
	}
}
