package runnerapi_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// refusedLevels returns the levels of the refusal lines in logs.
func refusedLevels(logs string) []string {
	var levels []string

	for line := range strings.Lines(logs) {
		if !strings.Contains(line, `msg="runner request refused"`) {
			continue
		}

		_, rest, _ := strings.Cut(line, "level=")
		level, _, _ := strings.Cut(rest, " ")
		levels = append(levels, level)
	}

	return levels
}

// checkLevel sends one request and checks that the server refuses it with one line
// of the level want.
func checkLevel(t *testing.T, logs *syncBuffer, name, want string, send func() (int, []byte)) {
	t.Helper()

	before := len(logs.String())
	status, _ := send()

	levels := refusedLevels(logs.String()[before:])
	if status < http.StatusBadRequest || len(levels) != 1 || levels[0] != want {
		t.Errorf("%s: status %d with the lines %v, want a refusal with one line at %s", name, status, levels, want)
	}
}

// newLoggedClaims returns the world of the claims routes and its log.
func newLoggedClaims(t *testing.T) (*claimWorld, *syncBuffer) {
	t.Helper()

	logs := &syncBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	w := newClaimWorldWith(t, identity.AdminOnly{}, func(b runnerapi.JobBlocker) runnerapi.JobBlocker { return b },
		func(cfg *runnerapi.Config) {
			cfg.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		})

	return w, logs
}

// forged is one request of a caller with no credentials.
type forged struct {
	release, proof, auth string
	body                 []byte
}

// forgedRequests returns the requests that fail at each check before the caller is
// verified, at the time now of the server.
func forgedRequests(t *testing.T, now time.Time) map[string]forged {
	t.Helper()

	proof := fmt.Sprintf("v1 sub=run-unknown t=%d n=%s sig=%s", now.UnixMilli(), newNonce(t),
		base64.RawURLEncoding.EncodeToString(make([]byte, 64)))
	empty := []byte(`{}`)

	return map[string]forged{
		"no release header":  {release: "", proof: "", auth: "", body: empty},
		"release not a form": {release: "x", proof: "", auth: "", body: empty},
		"old release":        {release: "0.1.0", proof: "", auth: "", body: empty},
		"release ahead":      {release: "99.0.0", proof: "", auth: "", body: empty},
		"large body":         {release: "0.4.0", proof: "", auth: "", body: make([]byte, protocol.MaxBody+1)},
		"broken body":        {release: "0.4.0", proof: "", auth: "", body: []byte(`{"a" x`)},
		"no proof":           {release: "0.4.0", proof: "", auth: "", body: empty},
		"broken proof":       {release: "0.4.0", proof: "v1 sub=x", auth: "", body: empty},
		"unknown runner":     {release: "0.4.0", proof: proof, auth: "", body: empty},
		"unknown job token":  {release: "0.4.0", proof: "", auth: "Bearer fake", body: empty},
		"unknown token":      {release: "0.4.0", proof: "", auth: "token fake", body: empty},
	}
}

// TestARefusalOfAnUnverifiedCallerIsDebug sends each forged request to each route
// of the runner API. No refusal writes a line above Debug, so a caller with no
// credentials cannot fill the log.
//
// Guard under test: callerVerified in refusedLevel.
func TestARefusalOfAnUnverifiedCallerIsDebug(t *testing.T) {
	t.Parallel()

	p := newProxyEnv(t)
	w, claimLogs := newLoggedClaims(t)
	seen := map[runnerapi.Scope]bool{}

	for _, tc := range []struct {
		env  *env
		logs *syncBuffer
	}{{p.env, p.logs}, {w.env, claimLogs}} {
		for _, rt := range tc.env.handler.Routes() {
			seen[rt.Scope] = true

			for name, f := range forgedRequests(t, tc.env.clock.now()) {
				// An upload is refused before the server reads its body.
				if rt.Method == http.MethodPut && name == "large body" {
					continue
				}

				checkLevel(t, tc.logs, rt.Method+" "+rt.Path+", "+name, "DEBUG",
					func() (int, []byte) { return tc.env.sendForged(rt.Method, rt.Path, f) })
			}
		}
	}

	for scope := runnerapi.ScopeJoinToken; scope <= runnerapi.ScopeProxySessionKey; scope++ {
		if !seen[scope] {
			t.Errorf("the test sent no request to a route of the scope %d", scope)
		}
	}
}

// sendForged sends f to the route.
func (e *env) sendForged(method, pattern string, f forged) (int, []byte) {
	e.t.Helper()

	path := strings.NewReplacer("{", "", "}", "").Replace(pattern)

	req, err := http.NewRequestWithContext(e.t.Context(), method, e.server.URL+path, bytes.NewReader(f.body))
	if err != nil {
		e.t.Fatalf("request: %v", err)
	}

	for name, value := range map[string]string{
		protocol.HeaderRelease: f.release, protocol.HeaderProof: f.proof, "Authorization": f.auth,
	} {
		if value != "" {
			req.Header.Set(name, value)
		}
	}

	return e.send(req)
}

// TestARefusalOfAVerifiedCallerIsWarn sends a refused request for each kind of
// credential, after the credential verified.
//
// Guard under test: each call of markVerified.
func TestARefusalOfAVerifiedCallerIsWarn(t *testing.T) {
	t.Parallel()

	s := newSessionEnv(t, wiringBackends()[0])

	// The order matters: the session needs a handoff token that is newer than the
	// token of the refused exchange.
	for _, tc := range []struct {
		name string
		send func() (int, []byte)
	}{
		{"runner key", func() (int, []byte) {
			return s.runner.call(protocol.PathHeartbeat, map[string]any{"claims": 1})
		}},
		{"handoff token", func() (int, []byte) {
			x := s.newExchange(s.runner.handoff(s.work.Operation))
			x.stepUser = []byte(`{"a":1}`)

			return s.sendExchange(x)
		}},
		{"session key", func() (int, []byte) {
			l := s.launch()

			return l.do(l.post(stepPath(protocol.PathSessionStepEnd, "init"), map[string]any{"exitCode": "x"}))
		}},
		{"join token", func() (int, []byte) {
			return s.newRunner("builder-3").join("pool-of-another", s.joinToken(s.pool))
		}},
	} {
		checkLevel(t, s.logs, tc.name, "WARN", tc.send)
	}
}

// TestARefusalOfAVerifiedClaimsCallerIsWarn is TestARefusalOfAVerifiedCallerIsWarn
// for the two tokens of the claims routes.
func TestARefusalOfAVerifiedClaimsCallerIsWarn(t *testing.T) {
	t.Parallel()

	w, logs := newLoggedClaims(t)
	path := strings.NewReplacer("{id}", w.wsID).Replace(runnerapi.PathWorkspaceClaims)

	for name, auth := range map[string]string{
		"access token": "token " + adminToken, "job token": "Bearer " + w.secret["job-1"],
	} {
		checkLevel(t, logs, name, "WARN", func() (int, []byte) {
			return w.call(t, http.MethodPost, path, auth, map[string]any{"base": 1})
		})
	}
}
