package gitwire_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/gitwire"
)

// Each test of this file checks a weakness that a review of the package
// found, so that the weakness does not come back.

// secretEncodings returns the fake secret in the forms that a format verb
// for numbers or characters gives for a byte slice.
func secretEncodings() map[string]string {
	secret := []byte(fakeSecret())
	forms := map[string]string{}

	for _, verb := range []string{"%d", "%o", "%b", "%c", "%U", "%x", "%X", "% x", "%q", "%v"} {
		forms[verb] = fmt.Sprintf(verb, secret)
	}

	return forms
}

// TestCredentialNeverPrintsAnEncodedSecret formats a credential with the
// verbs for numbers and characters. No verb may print the bytes of the
// secret, also not as a list of numbers.
func TestCredentialNeverPrintsAnEncodedSecret(t *testing.T) {
	t.Parallel()

	cred := testCredential(t, fakeHost)

	values := map[string]any{
		"credential": *cred, "pointer": cred, "slice": []gitwire.Credential{*cred},
		"struct": struct{ C gitwire.Credential }{C: *cred},
	}

	for name, value := range values {
		for _, verb := range []string{"%d", "%o", "%b", "%c", "%U", "%e", "%t", "%O", "%x", "%v", "%+v", "%#v", "%s"} {
			t.Run(name+" "+verb, func(t *testing.T) {
				t.Parallel()

				got := fmt.Sprintf(verb, value)

				for form, encoded := range secretEncodings() {
					if strings.Contains(got, encoded) {
						t.Fatalf("Sprintf(%q) of a %s prints the secret in the form of %s", verb, name, form)
					}
				}
			})
		}
	}
}

// newPlainServer is a test Git host with no TLS that records each request.
func newPlainServer(t *testing.T, handler http.HandlerFunc) *gitServer {
	t.Helper()

	g := &gitServer{srv: nil, mu: sync.Mutex{}, reqs: nil}
	g.srv = httptest.NewServer(g.record(handler))
	t.Cleanup(g.srv.Close)

	return g
}

// TestRedirectFollowedToAnotherPort checks the client with an HTTP client
// that follows a redirect to the same host name on another port, with TLS
// and with no TLS. net/http sends the Authorization header again to the
// same host name, so the client must refuse the redirect before the second
// request: the other port must get no request.
func TestRedirectFollowedToAnotherPort(t *testing.T) {
	t.Parallel()

	valid := serveGit(advertFor(gitwire.SHA1), packAnswer(minPack(gitwire.SHA1)))

	for _, stage := range stages() {
		for name, start := range map[string]func(*testing.T, http.HandlerFunc) *gitServer{
			"TLS": newGitServer, "no TLS": newPlainServer,
		} {
			t.Run(stage+" to another port with "+name, func(t *testing.T) {
				t.Parallel()

				other := start(t, valid)
				host := newGitServer(t, redirectTo(stage, http.StatusTemporaryRedirect, other.srv.URL))

				out := fetchWith(t, newClient(t, host.srv.Client()), host.request(t, gitwire.SHA1))

				assertClass(t, out.err, gitwire.ErrRedirect)

				if reqs := other.requests(); len(reqs) != 0 {
					t.Fatalf("the other port got %d requests, want none", len(reqs))
				}
			})
		}
	}
}

// TestAdvertisementOfTheLargestSize sends an advertisement of exactly the
// largest size, 64 KiB. The limit refuses an advertisement above it, not
// one that is equal to it.
func TestAdvertisementOfTheLargestSize(t *testing.T) {
	t.Parallel()

	const limit = 64 << 10

	body := advert("fetch=shallow")
	// One more line fills the advertisement to the limit: its length, the
	// key "pad=", the value and the line feed.
	pad := limit - len(body) - len("0000pad=\n")
	body = advert("fetch=shallow", "pad="+strings.Repeat("v", pad))

	if len(body) != limit {
		t.Fatalf("the test advertisement has %d bytes, want %d", len(body), limit)
	}

	out := fetch(t, newFakeDoer(body, packAnswer(minPack(gitwire.SHA1))), requestFor(t, gitwire.SHA1))
	if out.err != nil {
		t.Fatalf("Fetch with an advertisement of %d bytes = %v", limit, out.err)
	}
}

// TestErrorLineInAdvertisement sends an error line as the answer to the
// first request. It is a refusal of the Git host with a message, so the
// caller must get ErrRemote with the message, not ErrUnsupported.
func TestErrorLineInAdvertisement(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"first":                  pkt("ERR access denied or repository not exported\n"),
		"after the service line": pkt("# service=git-upload-pack\n") + flush + pkt("ERR access denied\n"),
		"after the version line": pkt("version 2\n") + pkt("ERR access denied\n"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			out := fetch(t, newFakeDoer(body, ""), requestFor(t, gitwire.SHA1))

			assertClass(t, out.err, gitwire.ErrRemote)

			if !strings.Contains(out.err.Error(), "access denied") {
				t.Fatalf("Fetch = %v, want the message of the Git host", out.err)
			}
		})
	}
}

// TestEscapedPathIsRefused checks that the client refuses a repository with
// an escaped character and sends no request. A path with an escaped slash
// and the same path decoded can name two repositories, and the client must
// not change the one into the other.
func TestEscapedPathIsRefused(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/acme%2Finfra.git", "/acme/infra%2egit", "/acme/%2e%2e/infra.git", "/acme/infra%00"} {
		doer := newFakeDoer(advertFor(gitwire.SHA1), packAnswer(minPack(gitwire.SHA1)))
		req := requestFor(t, gitwire.SHA1)
		req.Repository = "https://" + fakeHost + path

		out := fetch(t, doer, req)

		assertClass(t, out.err, gitwire.ErrInvalid)

		if calls := doer.sentCalls(); len(calls) != 0 {
			t.Fatalf("the client sent %d requests for the repository %s", len(calls), req.Repository)
		}
	}
}

// movedOrigin is a transport that gives each answer as the answer of another
// address, as a transport does that followed a redirect by itself.
type movedOrigin struct {
	next http.RoundTripper
}

func (m movedOrigin) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := m.next.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("send with the next transport: %w", err)
	}

	moved := req.Clone(req.Context())
	moved.URL.Host = "other.example"
	resp.Request = moved

	return resp, nil
}

// TestAnswerOfAnotherAddressIsRefused checks the origin check of the client
// alone: the redirect rule did not run, and the answer says that it came
// from another address. The client must not read it.
func TestAnswerOfAnotherAddressIsRefused(t *testing.T) {
	t.Parallel()

	doer := newFakeDoer(advertFor(gitwire.SHA1), packAnswer(minPack(gitwire.SHA1)))
	out := fetch(t, movedOrigin{next: doer}, requestFor(t, gitwire.SHA1))

	assertClass(t, out.err, gitwire.ErrRedirect)

	if calls := doer.sentCalls(); len(calls) != 1 {
		t.Fatalf("the client sent %d requests, want 1: no request after the answer of another address", len(calls))
	}
}
