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

// TestARefusalOfADeadJoinTokenIsDebug joins with a used and an expired
// token. Such a token proves nothing, so its holder cannot fill the log.
//
// Guard under test: CheckUse before markVerified in usableJoin.
func TestARefusalOfADeadJoinTokenIsDebug(t *testing.T) {
	t.Parallel()

	s := newSessionEnv(t, wiringBackends()[0])
	used, late := s.joinToken(s.pool), s.joinToken(s.pool)
	joinedWith(t, s, "builder-2", used)

	join := func(token string) func() (int, []byte) {
		return func() (int, []byte) { return s.newRunner("builder-3").join(s.pool, token) }
	}

	checkLevel(t, s.logs, "used token", "DEBUG", join(used))
	s.clock.advance(8 * 24 * time.Hour)
	checkLevel(t, s.logs, "expired token", "DEBUG", join(late))
}

// warnCase is a refused request of a verified caller to a route of the scope.
type warnCase struct {
	name  string
	scope runnerapi.Scope
	send  func() (int, []byte)
}

// TestARefusalOfAVerifiedCallerIsWarn sends a refused request for each kind of
// credential, after the credential verified.
//
// Guard under test: each call of markVerified.
func TestARefusalOfAVerifiedCallerIsWarn(t *testing.T) {
	t.Parallel()

	p := newProxyEnv(t)
	seen := map[runnerapi.Scope]bool{}

	for _, tc := range warnCases(p) {
		seen[tc.scope] = true

		checkLevel(t, p.logs, tc.name, "WARN", tc.send)
	}

	for _, rt := range p.handler.Routes() {
		if !seen[rt.Scope] {
			t.Errorf("no case has a verified caller of the scope %d of %s", rt.Scope, rt.Path)
		}

		// The handler of a join token marks the caller itself, so each such route
		// needs its own case.
		if rt.Scope == runnerapi.ScopeJoinToken && rt.Path != protocol.PathJoin {
			t.Errorf("no case has a join token for %s", rt.Path)
		}
	}
}

// warnCases returns the cases of the scopes that p serves. The order matters: the
// session needs a handoff token that is newer than the token of the refused exchange.
func warnCases(p *proxyEnv) []warnCase {
	unknownStep := func(token string) exchange {
		x := p.newExchange(token)
		x.stepUser = []byte(`{"a":1}`)

		return x
	}

	var l *launcher

	return []warnCase{
		{"runner key", runnerapi.ScopeRunnerKey, func() (int, []byte) {
			return p.runner.call(protocol.PathHeartbeat, map[string]any{"claims": 1})
		}},
		{"handoff token", runnerapi.ScopeHandoffToken, func() (int, []byte) {
			return p.sendExchange(unknownStep(p.runner.handoff(p.work.Operation)))
		}},
		{"session key", runnerapi.ScopeSessionKey, func() (int, []byte) {
			// A claim has one session, so the case of the proxy uses this one.
			l = p.launch()

			return l.do(l.post(stepPath(protocol.PathSessionStepEnd, "init"), map[string]any{"exitCode": "x"}))
		}},
		{"proxy handoff token", runnerapi.ScopeProxyHandoffToken, func() (int, []byte) {
			return p.proxyExchange(unknownStep(p.proxyHandoff()))
		}},
		{"proxy session key", runnerapi.ScopeProxySessionKey, func() (int, []byte) {
			// The proof verifies, and the kind of the session is wrong.
			return l.do(l.post(protocol.PathProxyUpstreamCredential, nil))
		}},
		{"join token", runnerapi.ScopeJoinToken, func() (int, []byte) {
			return p.newRunner("builder-3").join("pool-of-another", p.joinToken(p.pool))
		}},
	}
}

// TestARefusalOfALateReportIsWarn sends the reports of a job that a restore ended or
// removed, after the lease of the claim passed. The session key proved the runner, so
// an operator sees the refusal.
//
// Guard under test: markVerified in lateReport.
func TestARefusalOfALateReportIsWarn(t *testing.T) {
	t.Parallel()

	for _, tc := range lateCases() {
		if !tc.lapsed {
			continue
		}

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, l, _ := restoredSession(t, wiringBackends()[0], tc)

			checkLevel(t, s.logs, "step end", "WARN", func() (int, []byte) {
				return l.do(l.post(stepPath(protocol.PathSessionStepEnd, "init"), lateStepEnd()))
			})
			checkLevel(t, s.logs, "finish", "WARN", func() (int, []byte) {
				return l.do(
					l.post(
						protocol.PathSessionFinish,
						protocol.Finish{
							Succeeded:     false,
							Message:       "",
							ResourcesLeft: nil,
							LeaseLost:     false,
							UnstoredState: nil,
						},
					),
				)
			})
		})
	}
}

// TestARefusalOfAVerifiedClaimsCallerIsWarn is TestARefusalOfAVerifiedCallerIsWarn
// for the two tokens of the claims routes. The handler of a job token route marks
// the caller itself, so the test calls each of these routes.
func TestARefusalOfAVerifiedClaimsCallerIsWarn(t *testing.T) {
	t.Parallel()

	w, logs := newLoggedClaims(t)
	path := strings.NewReplacer("{id}", "ws-unknown", "{claimID}", "claim-unknown")
	routes := 0

	for _, rt := range w.env.handler.Routes() {
		if rt.Scope != runnerapi.ScopeJobToken {
			continue
		}

		routes++

		for name, auth := range map[string]string{
			"access token": "token " + adminToken, "job token": "Bearer " + w.secret["job-1"],
		} {
			checkLevel(t, logs, rt.Method+" "+rt.Path+", "+name, "WARN", func() (int, []byte) {
				return w.call(t, rt.Method, path.Replace(rt.Path), auth, map[string]any{})
			})
		}
	}

	if routes == 0 {
		t.Error("the handler has no route for a job token")
	}
}
