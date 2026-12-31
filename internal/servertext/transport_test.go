package servertext_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/internal/servertext"
)

const fakePassword = "fake-password-for-tests"

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func newRequest(t *testing.T, target string) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	return req
}

// answer returns an answer with the status and the body.
func answer(status int, body io.Reader) *http.Response {
	rec := httptest.NewRecorder()
	rec.WriteHeader(status)

	resp := rec.Result()
	resp.Body = io.NopCloser(body)

	return resp
}

// echo answers text in the status text, in a header, in a trailer and in the
// body.
func echo(text string) roundTrip {
	return func(*http.Request) (*http.Response, error) {
		resp := answer(http.StatusBadRequest, strings.NewReader(text))
		resp.Status = "400 " + text
		resp.Header = http.Header{"Location": {"/next?t=" + text}}
		resp.Trailer = http.Header{"X-Trailer": {text}}
		resp.ContentLength = int64(len(text))

		return resp, nil
	}
}

// received is what a command reads from an answer.
type received struct {
	status, location, trailer, body string
	length                          int64
}

// send sends req through transport and reads the answer.
func send(t *testing.T, transport *servertext.Transport, req *http.Request) received {
	t.Helper()

	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	body, err := io.ReadAll(resp.Body)
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		t.Fatal(err)
	}

	return received{
		status: resp.Status, location: resp.Header.Get("Location"), trailer: resp.Trailer.Get("X-Trailer"),
		body: string(body), length: resp.ContentLength,
	}
}

// TestTransportRemovesTheCredentialsOfTheRequest sends each kind of credential
// and gets it back in each part of the answer.
func TestTransportRemovesTheCredentialsOfTheRequest(t *testing.T) {
	t.Parallel()

	const server = "https://dustpan.example/"

	withHeader := func(name, value string) *http.Request {
		req := newRequest(t, server)
		req.Header.Set(name, value)

		return req
	}

	basic := newRequest(t, server)
	basic.SetBasicAuth("user", fakePassword)

	basicValue := basic.Header.Get("Authorization")

	proxyURL, err := url.Parse(fakecred.URL("http", "user", fakePassword, "proxy.example", ""))
	if err != nil {
		t.Fatal(err)
	}

	proxy := func(*http.Request) (*url.URL, error) { return proxyURL, nil }
	userProxy := func(*http.Request) (*url.URL, error) {
		return &url.URL{Scheme: "http", Host: "proxy.example", User: url.User(fakePassword)}, nil
	}
	userValue := base64.StdEncoding.EncodeToString([]byte(fakePassword + ":"))

	for name, tc := range map[string]struct {
		req   *http.Request
		proxy func(*http.Request) (*url.URL, error)
		echo  string
	}{
		"Bearer":              {withHeader("Authorization", "Bearer "+fakeToken), nil, fakeToken},
		"another scheme":      {withHeader("Authorization", "token "+fakeToken), nil, fakeToken},
		"no scheme":           {withHeader("Authorization", fakeToken), nil, fakeToken},
		"proxy header":        {withHeader("Proxy-Authorization", "Bearer "+fakeToken), nil, fakeToken},
		"Basic header":        {basic, nil, strings.TrimPrefix(basicValue, "Basic ")},
		"Basic password":      {basic, nil, fakePassword},
		"password of the URL": {newRequest(t, fakecred.URL("https", "user", fakePassword, "dustpan.example", "")), nil, fakePassword},
		"proxy password":      {newRequest(t, server), proxy, fakePassword},
		"proxy Basic value":   {newRequest(t, server), proxy, strings.TrimPrefix(basicValue, "Basic ")},
		"proxy user name":     {newRequest(t, server), userProxy, fakePassword},
		"proxy user value":    {newRequest(t, server), userProxy, userValue},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			transport := &servertext.Transport{Next: echo(tc.echo), Proxy: tc.proxy}

			got := send(t, transport, tc.req)
			want := received{
				status: "400 " + servertext.Removed, location: "/next?t=" + servertext.Removed,
				trailer: servertext.Removed, body: servertext.Removed, length: int64(len(servertext.Removed)),
			}
			if got != want {
				t.Errorf("answer = %+v, want %+v", got, want)
			}
		})
	}
}

// TestTransportKeepsACorrectAnswer has a proxy password that is a usual word.
func TestTransportKeepsACorrectAnswer(t *testing.T) {
	t.Parallel()

	proxyURL, err := url.Parse(fakecred.URL("http", "user", "manifest", "proxy.example", ""))
	if err != nil {
		t.Fatal(err)
	}

	for status, want := range map[int]string{
		http.StatusOK: "the manifest", http.StatusBadGateway: "the " + servertext.Removed,
	} {
		next := roundTrip(func(*http.Request) (*http.Response, error) {
			return answer(status, strings.NewReader("the manifest")), nil
		})

		transport := &servertext.Transport{Next: next, Proxy: http.ProxyURL(proxyURL)}

		if got := send(t, transport, newRequest(t, "https://dustpan.example/")); got.body != want {
			t.Errorf("the body of a %d answer = %q, want %q", status, got.body, want)
		}
	}
}

var errMalformed = errors.New("malformed HTTP response")

// TestTransportRemovesTheCredentialFromAnError covers an answer that net/http
// cannot read: its error quotes the bytes of the server.
func TestTransportRemovesTheCredentialFromAnError(t *testing.T) {
	t.Parallel()

	req := newRequest(t, "https://dustpan.example/")
	req.Header.Set("Authorization", "Bearer "+fakeToken)

	broken := fmt.Errorf("%w %q", errMalformed, "Bearer "+fakeToken)

	for name, next := range map[string]roundTrip{
		"round trip": func(*http.Request) (*http.Response, error) { return nil, broken },
		"body": func(*http.Request) (*http.Response, error) {
			return answer(http.StatusOK, io.MultiReader(strings.NewReader("part"), brokenReader{broken})), nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			resp, err := (&servertext.Transport{Next: next, Proxy: nil}).RoundTrip(req)
			if err == nil {
				_, err = io.ReadAll(resp.Body)
				if closeErr := resp.Body.Close(); closeErr != nil {
					t.Fatal(closeErr)
				}
			}

			if !errors.Is(err, errMalformed) {
				t.Fatalf("error = %v, want the cause", err)
			}

			if want := `malformed HTTP response "Bearer ` + servertext.Removed + `"`; err.Error() != want {
				t.Errorf("error = %q, want %q", err, want)
			}
		})
	}
}

type brokenReader struct{ err error }

func (r brokenReader) Read([]byte) (int, error) { return 0, r.err }

// endless is a body with no end.
type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }

func TestTransportStopsAnAnswerThatIsTooLarge(t *testing.T) {
	t.Parallel()

	next := roundTrip(func(*http.Request) (*http.Response, error) {
		return answer(http.StatusOK, endless{}), nil
	})

	resp, err := (&servertext.Transport{Next: next, Proxy: nil}).RoundTrip(newRequest(t, "https://dustpan.example/"))
	if err != nil {
		t.Fatal(err)
	}

	n, err := io.Copy(io.Discard, resp.Body)
	if !errors.Is(err, servertext.ErrAnswerTooLarge) || n != servertext.MaxAnswer+1 {
		t.Errorf("read %d bytes with the error %v", n, err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Error(err)
	}
}
