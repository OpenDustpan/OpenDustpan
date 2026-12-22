package servertext_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/servertext"
)

// keepRequest returns a request for a file with a credential.
func keepRequest(t *testing.T) *http.Request {
	t.Helper()

	req := newRequest(t, "https://dustpan.example/")
	req.Header.Set("Authorization", "Bearer "+fakeToken)

	return req.WithContext(servertext.KeepFileBody(req.Context()))
}

// fileAnswer answers status with body, and the credential in the status text
// and in a header.
func fileAnswer(status int, body io.Reader) roundTrip {
	return func(req *http.Request) (*http.Response, error) {
		var resp http.Response

		resp.Status, resp.StatusCode, resp.Request = "text "+fakeToken, status, req
		resp.Header = http.Header{"X-Echo": {fakeToken}}
		resp.Body = io.NopCloser(body)

		return &resp, nil
	}
}

// TestKeepFileBody_LargeFile proves that a file above the limit of an answer
// arrives as it is, also with the bytes of the credential in it, and that the
// status text and the headers hold no credential.
func TestKeepFileBody_LargeFile(t *testing.T) {
	t.Parallel()

	const more = 1 << 20

	next := fileAnswer(http.StatusOK,
		io.MultiReader(strings.NewReader(fakeToken), io.LimitReader(endless{}, servertext.MaxAnswer+more)),
	)

	resp, err := (&servertext.Transport{Next: next, Proxy: nil}).RoundTrip(keepRequest(t))
	if err != nil {
		t.Fatal(err)
	}

	start := make([]byte, len(fakeToken))
	if _, err = io.ReadFull(resp.Body, start); err != nil || string(start) != fakeToken {
		t.Errorf("the file starts with %q, %v", start, err)
	}

	n, err := io.Copy(io.Discard, resp.Body)
	if err = errors.Join(err, resp.Body.Close()); err != nil || n != servertext.MaxAnswer+more {
		t.Errorf("read %d more bytes with the error %v", n, err)
	}

	if text := resp.Status + resp.Header.Get("X-Echo"); strings.Contains(text, fakeToken) {
		t.Errorf("the status text and the header = %q", text)
	}
}

// TestKeepFileBody_OtherAnswers proves that the filter stays for each other
// status, and for a 200 answer to a request that did not ask for a file.
func TestKeepFileBody_OtherAnswers(t *testing.T) {
	t.Parallel()

	plain := newRequest(t, "https://dustpan.example/")
	plain.Header.Set("Authorization", "Bearer "+fakeToken)

	for name, tc := range map[string]struct {
		req    *http.Request
		status int
	}{
		"200 with no file": {plain, http.StatusOK},
		"201":              {keepRequest(t), http.StatusCreated},
		"206":              {keepRequest(t), http.StatusPartialContent},
		"302":              {keepRequest(t), http.StatusFound},
		"403":              {keepRequest(t), http.StatusForbidden},
		"500":              {keepRequest(t), http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			next := fileAnswer(tc.status, strings.NewReader(fakeToken))

			resp, err := (&servertext.Transport{Next: next, Proxy: nil}).RoundTrip(tc.req)
			if err != nil {
				t.Fatal(err)
			}

			body, err := io.ReadAll(resp.Body)
			if err = errors.Join(err, resp.Body.Close()); err != nil || string(body) != servertext.Removed {
				t.Errorf("body = %q, %v; want %q", body, err, servertext.Removed)
			}
		})
	}
}

// brokenFile is a body that fails at the read and at the close.
type brokenFile struct{ err error }

func (b brokenFile) Read([]byte) (int, error) { return 0, b.err }

func (b brokenFile) Close() error { return b.err }

// TestKeepFileBody_Errors proves that the errors of the body hold no
// credential and keep their cause.
func TestKeepFileBody_Errors(t *testing.T) {
	t.Parallel()

	next := roundTrip(func(*http.Request) (*http.Response, error) {
		var resp http.Response

		resp.StatusCode = http.StatusOK
		resp.Body = brokenFile{fmt.Errorf("%w %q", errMalformed, "Bearer "+fakeToken)}

		return &resp, nil
	})

	resp, err := (&servertext.Transport{Next: next, Proxy: nil}).RoundTrip(keepRequest(t))
	if err != nil {
		t.Fatal(err)
	}

	_, readErr := io.ReadAll(resp.Body)

	for name, err := range map[string]error{"read": readErr, "close": resp.Body.Close()} {
		if err == nil || !errors.Is(err, errMalformed) || strings.Contains(err.Error(), fakeToken) {
			t.Errorf("%s: error = %v, want the cause and no credential", name, err)
		}
	}
}
