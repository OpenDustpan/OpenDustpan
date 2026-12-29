package sessionauth_test

import (
	"errors"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestSignInFromBodyRefusesAnotherSite sends each request that a page of
// another site can send without a CORS preflight, and each request of the
// console and of a client that is not a browser, to the check against login
// CSRF directly.
func TestSignInFromBodyRefusesAnotherSite(t *testing.T) {
	t.Parallel()

	const (
		json  = "application/json"
		evil  = "https://evil.example"
		cross = "cross-site"
	)

	var (
		site  = sessionauth.ErrSignInOtherSite
		media = sessionauth.ErrSignInMediaType
	)

	cases := []struct {
		name    string
		headers map[string]string
		want    error
	}{
		{"a form of text/plain", map[string]string{"Content-Type": "text/plain"}, media},
		{"a form of text/plain with a charset", map[string]string{"Content-Type": "text/plain; charset=utf-8"}, media},
		{"a URL-encoded form", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, media},
		{"a multipart form", map[string]string{"Content-Type": "multipart/form-data; boundary=x"}, media},
		{"no media type", map[string]string{}, media},
		{"a media type that does not parse", map[string]string{"Content-Type": "application/json; ="}, media},
		{"a JSON look-alike", map[string]string{"Content-Type": "application/json-seq"}, media},
		{"JSON from a foreign origin", map[string]string{"Content-Type": json, "Origin": evil}, site},
		{"JSON from the null origin", map[string]string{"Content-Type": json, "Origin": "null"}, site},
		{"JSON from an origin with another port", map[string]string{
			"Content-Type": json, "Origin": consoleOrigin + ":8443",
		}, site},
		{"JSON marked cross-site", map[string]string{"Content-Type": json, "Sec-Fetch-Site": cross}, site},
		{"JSON from the console marked cross-site", map[string]string{
			"Content-Type": json, "Origin": consoleOrigin, "Sec-Fetch-Site": cross,
		}, site},
		{"text/plain from the console", map[string]string{
			"Content-Type": "text/plain", "Origin": consoleOrigin, "Sec-Fetch-Site": "same-origin",
		}, media},
		{"text/plain of another site", map[string]string{
			"Content-Type": "text/plain", "Origin": evil, "Sec-Fetch-Site": cross,
		}, site},
		{"JSON from the console", map[string]string{
			"Content-Type": json, "Origin": consoleOrigin, "Sec-Fetch-Site": "same-origin",
		}, nil},
		{"JSON with a charset from the console", map[string]string{
			"Content-Type": "application/json; charset=utf-8", "Origin": consoleOrigin,
		}, nil},
		{"JSON marked same-origin with no origin", map[string]string{
			"Content-Type": json, "Sec-Fetch-Site": "same-origin",
		}, nil},
		{"JSON of a client that is not a browser", map[string]string{"Content-Type": json}, nil},
		{"JSON in upper case", map[string]string{"Content-Type": "APPLICATION/JSON"}, nil},
	}

	var none session.Match

	c := newChecker(t, &fakeSessions{err: nil, match: none, entry: noEntry(), signOut: false, calls: 0})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := request(t, http.MethodPost, "", tc.headers)
			if got := c.SignInFromBody(r); !errors.Is(got, tc.want) {
				t.Fatalf("SignInFromBody = %v, want %v", got, tc.want)
			}
		})
	}
}

// repeatedHeaderCases returns the requests with one header two times. The first
// value of each request passes the check alone.
func repeatedHeaderCases() []struct {
	name, header string
	values       []string
	want         error
} {
	const (
		evil  = "https://evil.example"
		cross = "cross-site"
	)

	site := sessionauth.ErrSignInOtherSite

	return []struct {
		name, header string
		values       []string
		want         error
	}{
		{"the console and a foreign origin", "Origin", []string{consoleOrigin, evil}, site},
		{"no text and a foreign origin", "Origin", []string{"", evil}, site},
		{"the console two times", "Origin", []string{consoleOrigin, consoleOrigin}, site},
		{"same-origin and cross-site", "Sec-Fetch-Site", []string{"same-origin", cross}, site},
		{"no text and cross-site", "Sec-Fetch-Site", []string{"", cross}, site},
		{
			"JSON and text/plain", "Content-Type",
			[]string{"application/json", "text/plain"},
			sessionauth.ErrSignInMediaType,
		},
	}
}

// TestSignInRefusesARepeatedHeader proves that the check against login CSRF
// reads no header that the request has more than one time: the first value
// would hide the others. A browser sends each of these headers one time.
func TestSignInRefusesARepeatedHeader(t *testing.T) {
	t.Parallel()

	var none session.Match

	c := newChecker(t, &fakeSessions{err: nil, match: none, entry: noEntry(), signOut: false, calls: 0})

	for _, tc := range repeatedHeaderCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := request(t, http.MethodPost, "", map[string]string{"Content-Type": "application/json"})
			r.Header[tc.header] = tc.values

			if got := c.SignInFromBody(r); !errors.Is(got, tc.want) {
				t.Errorf("SignInFromBody with %s %q = %v, want %v", tc.header, tc.values, got, tc.want)
			}
		})
	}
}

// TestSessionRefusesARepeatedHeader proves the same for a request with a
// session cookie. The request reaches no store.
func TestSessionRefusesARepeatedHeader(t *testing.T) {
	t.Parallel()

	secret := newSecret(t)
	raw, csrf := secret.Reveal(), session.CSRFValue(secret)

	for _, tc := range repeatedHeaderCases() {
		if tc.header == "Content-Type" {
			continue // The check of a session does not read the media type.
		}

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var none session.Match

			f := &fakeSessions{err: nil, match: none, entry: noEntry(), signOut: false, calls: 0}
			r := request(t, http.MethodPost, raw, map[string]string{sessionauth.CSRFHeader: csrf})
			r.Header["Sec-Fetch-Site"] = []string{"same-origin"}
			r.Header[tc.header] = tc.values

			_, _, err := newChecker(t, f).Authenticate(r)
			if !errors.Is(err, sessionauth.ErrOtherSite) || f.calls != 0 {
				t.Errorf("Authenticate with %s %q = %v with %d store calls, want ErrOtherSite and none",
					tc.header, tc.values, err, f.calls)
			}
		})
	}
}

// TestSignInFromOriginRefusesAnotherSite sends each request of another site,
// of the console and of a client that is not a browser to the check of a
// sign-in step with no body. The media type does not count.
func TestSignInFromOriginRefusesAnotherSite(t *testing.T) {
	t.Parallel()

	const (
		evil  = "https://evil.example"
		cross = "cross-site"
	)

	site := sessionauth.ErrSignInOtherSite

	cases := []struct {
		name    string
		headers map[string]string
		want    error
	}{
		{"a foreign origin", map[string]string{"Origin": evil}, site},
		{"the null origin", map[string]string{"Origin": "null"}, site},
		{"an origin with another port", map[string]string{"Origin": consoleOrigin + ":8443"}, site},
		{"marked cross-site", map[string]string{"Sec-Fetch-Site": cross}, site},
		{"the console marked cross-site", map[string]string{"Origin": consoleOrigin, "Sec-Fetch-Site": cross}, site},
		{"text/plain of another site", map[string]string{
			"Content-Type": "text/plain", "Origin": evil, "Sec-Fetch-Site": cross,
		}, site},
		{"the console with no body", map[string]string{"Origin": consoleOrigin, "Sec-Fetch-Site": "same-origin"}, nil},
		{"the console with text/plain", map[string]string{"Content-Type": "text/plain", "Origin": consoleOrigin}, nil},
		{"a client that is not a browser", map[string]string{}, nil},
	}

	var none session.Match

	c := newChecker(t, &fakeSessions{err: nil, match: none, entry: noEntry(), signOut: false, calls: 0})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := request(t, http.MethodPost, "", tc.headers)
			if got := c.SignInFromOrigin(r); !errors.Is(got, tc.want) {
				t.Fatalf("SignInFromOrigin = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSignInChecksOfANilCheckerRefuse proves that both sign-in checks fail
// closed with no checker: a request that a checker passes is refused.
func TestSignInChecksOfANilCheckerRefuse(t *testing.T) {
	t.Parallel()

	var c *sessionauth.Checker

	headers := map[string]string{"Content-Type": "application/json", "Origin": consoleOrigin}

	err := c.SignInFromBody(request(t, http.MethodPost, "", headers))
	if !errors.Is(err, sessionauth.ErrSignInOtherSite) {
		t.Fatalf("SignInFromBody of a nil checker = %v, want a refusal", err)
	}

	err = c.SignInFromOrigin(request(t, http.MethodPost, "", headers))
	if !errors.Is(err, sessionauth.ErrSignInOtherSite) {
		t.Fatalf("SignInFromOrigin of a nil checker = %v, want a refusal", err)
	}
}
