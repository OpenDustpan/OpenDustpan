package runnerapi_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	// tooOld is a release below the range of serverRelease, and
	// supportedReleases is that range.
	tooOld            = "0.1.0"
	supportedReleases = "0.2.x to 0.4.x"
)

// checkSupported fails unless the answer is version-unsupported with the range
// of the server.
func checkSupported(t *testing.T, status int, body []byte) {
	t.Helper()

	var got protocol.Error

	decode(t, body, &got)

	want := protocol.Error{
		Code: protocol.ErrorVersionUnsupported, Message: runner.ErrVersionUnsupported.Error(),
		Supported: supportedReleases,
	}
	if status != http.StatusUpgradeRequired || got != want {
		t.Errorf("answer = %d %+v, want 426 %+v", status, got, want)
	}
}

// pathWildcard is a wildcard of a ServeMux pattern.
var pathWildcard = regexp.MustCompile(`\{[^}]+\}`)

// sendRelease sends the route an empty request of the release and returns the
// status and the body.
func (e *env) sendRelease(t *testing.T, method, pattern, release string) (int, []byte) {
	t.Helper()

	url := e.server.URL + pathWildcard.ReplaceAllString(pattern, "1")

	req, err := http.NewRequestWithContext(t.Context(), method, url, http.NoBody)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.Header.Set(protocol.HeaderRelease, release)

	return e.send(req)
}

// TestEveryRouteNamesTheSupportedReleases sends each route of the handler, for
// the runner, the launcher, the job proxy and the apply claims, a request of a
// release that is too old. A release that is too new gets no range.
func TestEveryRouteNamesTheSupportedReleases(t *testing.T) {
	t.Parallel()

	e := newClaimWorld(t, allowAllAuthorizer{}).env
	served := map[string]bool{}

	for _, pattern := range e.handler.RegisteredPatterns() {
		method, path, _ := strings.Cut(pattern, " ")
		served[path] = true

		t.Run(pattern, func(t *testing.T) {
			t.Parallel()

			status, body := e.sendRelease(t, method, path, tooOld)
			checkSupported(t, status, body)

			status, body = e.sendRelease(t, method, path, "0.5.0")

			var got protocol.Error

			decode(t, body, &got)

			if status != http.StatusUpgradeRequired || got.Code != protocol.ErrorVersionAhead || got.Supported != "" {
				t.Errorf("a newer release = %d %+v, want 426 version-ahead with no range", status, got)
			}
		})
	}

	// The claim routes are optional, so the test checks that its handler has them.
	for path := range protocolPaths() {
		if !served[path] {
			t.Errorf("the handler of the test does not serve %s", path)
		}
	}

	if !served[runnerapi.PathWorkspaceClaims] || !served[runnerapi.PathWorkspaceClaimRenew] {
		t.Error("the handler of the test does not serve the claim routes")
	}
}

// TestExchangeBodyNamesTheSupportedReleases sends both session exchanges a
// header with a release that the server accepts and a body with one that is
// too old.
func TestExchangeBodyNamesTheSupportedReleases(t *testing.T) {
	t.Parallel()

	p := newProxyEnv(t)

	for name, send := range map[string]func(exchange) (int, []byte){
		"launcher": p.sendExchange, "job proxy": p.proxyExchange,
	} {
		x := p.newExchange(runner.HandoffTokenPrefix + strings.Repeat("a", 64))
		x.mutate = func(raw []byte) []byte {
			return bytes.Replace(raw, []byte(`"0.4.0"`), []byte(`"`+tooOld+`"`), 1)
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			status, body := send(x)
			checkSupported(t, status, body)
		})
	}
}

// serverTransport sends the requests of the launcher code to the test server.
type serverTransport struct{ e *env }

// Do implements session.Transport.
func (s serverTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	hr, err := http.NewRequestWithContext(ctx, req.Method, s.e.server.URL+req.Path, bytes.NewReader(req.Body))
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}

	for k, v := range req.Header {
		hr.Header.Set(k, v)
	}

	status, body := s.e.send(hr)

	return &session.Response{Status: status, Body: body, RetryAfter: 0}, nil
}

// TestLauncherShowsTheRangeOfTheServer sends the answers of the real handler
// through the session code of the launcher: the form that the server writes is
// the form that the launcher accepts.
func TestLauncherShowsTheRangeOfTheServer(t *testing.T) {
	t.Parallel()

	const want = "the server answered with the status 426 and the code version-unsupported, " +
		"and accepts the releases " + supportedReleases

	s := newSessionEnv(t, backends()[0])
	client := &session.Client{
		Server: serverURL, Transport: serverTransport{e: s.env}, Release: tooOld, Now: s.clock.now, StepUser: nil,
	}
	token := s.runner.handoff(s.work.Operation)

	check := func(call string, err error) {
		t.Helper()

		if !errors.Is(err, session.ErrVersionUnsupported) || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%s = %v, want the end %q", call, err, want)
		}
	}

	_, err := session.Open(t.Context(), client, token)
	check("Open", err)

	client.Release = "0.4.0"

	sess, err := session.Open(t.Context(), client, token)
	if err != nil {
		t.Fatalf("Open with a release in the range: %v", err)
	}

	client.Release = tooOld

	_, err = sess.Renew(t.Context())
	check("Renew", err)
}
