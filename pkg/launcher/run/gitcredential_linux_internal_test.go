//go:build linux

package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	gitTestHost = "git.example.test"
	gitTestUser = "x-access-token"
	// gitTestRepo is the repository of the git credential of these tests, and
	// gitTestPath the path that git sends for it.
	gitTestRepo = "acme/infra"
	gitTestPath = gitTestRepo + ".git"
	// gitTestValue is the git token of these tests. It is not a credential
	// of any Git host.
	gitTestValue  = "git-test-token-0123456789"
	gitTestAnswer = `{"token":"` + gitTestValue + `","username":"` + gitTestUser + `"}` + "\n"
)

// gitClock is the clock of the git credential tests.
func gitClock() time.Time { return time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC) }

// noGit returns the git credential of a helper that holds none.
func noGit() gitCredential {
	return gitCredential{host: "", repository: "", username: "", token: "", expires: time.Time{}, hidden: nil}
}

// testGit returns a git credential for host that expires one hour after
// gitClock.
func testGit(host string) gitCredential {
	return gitCredential{
		host: host, repository: gitTestRepo, username: gitTestUser, token: gitTestValue,
		expires: gitClock().Add(time.Hour),
		hidden:  nil,
	}
}

// gitRequest returns the request line of kind for host. A git request has the
// path of the repository of the credential.
func gitRequest(t *testing.T, kind, host string) []byte {
	t.Helper()

	fields := map[string]string{"kind": kind, "host": host}
	if kind == "git" {
		fields["path"] = gitTestPath
	}

	line, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the request: %v", err)
	}

	return append(line, '\n')
}

// TestHelperServerGitAnswer sends git requests over the socket to a helper
// server that holds a git credential. Only the exact host of the credential,
// with its port, gets the token and the user name, and only before the expiry.
// Every other host gets the answer with no credential.
//
// Removal test: remove the host comparison of gitAnswer, and each row of
// another host gets the token. Remove the expiry check, and the rows of an
// expired credential get it. Remove the check that the server holds a
// credential, and the row with no credential gets an answer with a user name.
func TestHelperServerGitAnswer(t *testing.T) {
	t.Parallel()

	const ipv6 = "[2001:db8::1]:443"
	const withPort = gitTestHost + ":8443"

	rows := []struct {
		name string
		cred gitCredential
		now  time.Time
		host string
		want string
	}{
		{"IPv6 with a port", testGit(ipv6), gitClock(), ipv6, gitTestAnswer},
		{"the host of the credential", testGit(gitTestHost), gitClock(), gitTestHost, gitTestAnswer},
		{"the host in upper case", testGit(gitTestHost), gitClock(), "GIT.Example.TEST", gitTestAnswer},
		{"the host with its port", testGit(withPort), gitClock(), withPort, gitTestAnswer},
		{
			"one nanosecond before the expiry",
			testGit(gitTestHost),
			gitClock().Add(time.Hour - 1),
			gitTestHost,
			gitTestAnswer,
		},

		{"another host", testGit(gitTestHost), gitClock(), "other.example.test", emptyAnswer},
		{"a subdomain", testGit(gitTestHost), gitClock(), "evil." + gitTestHost, emptyAnswer},
		{"the parent domain", testGit(gitTestHost), gitClock(), "example.test", emptyAnswer},
		{"a host that ends with the host", testGit(gitTestHost), gitClock(), "x" + gitTestHost, emptyAnswer},
		{"a host that starts with the host", testGit(gitTestHost), gitClock(), gitTestHost + ".evil.test", emptyAnswer},
		{"a prefix of the host", testGit(gitTestHost), gitClock(), "git.example.tes", emptyAnswer},
		{"a trailing dot", testGit(gitTestHost), gitClock(), gitTestHost + ".", emptyAnswer},
		{"port 443 for a credential with no port", testGit(gitTestHost), gitClock(), gitTestHost + ":443", emptyAnswer},
		{"no port for a credential with port 443", testGit(gitTestHost + ":443"), gitClock(), gitTestHost, emptyAnswer},
		{"no port for a credential with a port", testGit(withPort), gitClock(), gitTestHost, emptyAnswer},
		{"another port", testGit(withPort), gitClock(), gitTestHost + ":8444", emptyAnswer},
		{"a look-alike host in punycode", testGit(gitTestHost), gitClock(), "xn--gt-vma.example.test", emptyAnswer},
		{"the server host", testGit(gitTestHost), gitClock(), testHost, emptyAnswer},
		{"no credential", noGit(), gitClock(), gitTestHost, emptyAnswer},
		{
			"a credential with no token",
			gitCredential{
				host: gitTestHost, repository: gitTestRepo, username: gitTestUser, token: "",
				expires: gitClock().Add(time.Hour),
				hidden:  nil,
			},
			gitClock(), gitTestHost, emptyAnswer,
		},
		{"at the expiry", testGit(gitTestHost), gitClock().Add(time.Hour), gitTestHost, emptyAnswer},
		{"after the expiry", testGit(gitTestHost), gitClock().Add(2 * time.Hour), gitTestHost, emptyAnswer},
		{
			"a credential with no expiry",
			gitCredential{
				host: gitTestHost, repository: gitTestRepo, username: gitTestUser, token: gitTestValue,
				expires: time.Time{},
				hidden:  nil,
			},
			gitClock(), gitTestHost, emptyAnswer,
		},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := testConfig(t, testTimeout)
			cfg.git = tc.cred
			cfg.now = func() time.Time { return tc.now }

			s, path := startTestHelper(t, cfg)
			c := dialHelper(t, path)

			sendAll(c, gitRequest(t, "git", tc.host))

			if got := readReply(t, c); string(got) != tc.want {
				t.Fatalf("the answer for %q = %q, want %q", tc.host, got, tc.want)
			}

			checkDenials(t, denialsAfterClose(t, s), nil)
		})
	}
}

// TestHelperServerGitLookAlikeHost proves that a host with a letter that is
// not ASCII gets no answer at all: the request check refuses it before the
// comparison with the host of the credential.
func TestHelperServerGitLookAlikeHost(t *testing.T) {
	t.Parallel()

	cfg := testConfig(t, testTimeout)
	// The host of the credential holds the same look-alike letter, as if the
	// checks of the launcher had let it pass.
	const lookAlike = "g\u0456t.example.test"
	cfg.git = testGit(lookAlike)

	s, path := startTestHelper(t, cfg)
	c := dialHelper(t, path)

	sendAll(c, gitRequest(t, "git", lookAlike))

	if got := readReply(t, c); len(got) != 0 {
		t.Fatalf("the server sent %q, want no bytes", got)
	}

	checkDenials(t, denialsAfterClose(t, s), []protocol.HelperDenial{
		{Reason: protocol.HelperDeniedRequest, Count: 1},
	})
}

func TestHelperServerMalformedHost(t *testing.T) {
	t.Parallel()

	for _, host := range []string{":", "[]", "canary..test", "[::1]:bad"} {
		cfg := testConfig(t, testTimeout)
		// Match the malformed host so the comparison cannot hide a missing check.
		cfg.git = testGit(host)
		cfg.now = gitClock

		s, path := startTestHelper(t, cfg)
		c := dialHelper(t, path)
		sendAll(c, gitRequest(t, "git", host))

		if len(readReply(t, c)) != 0 {
			t.Fatal("the server replied to a malformed host")
		}

		checkDenials(t, denialsAfterClose(t, s), []protocol.HelperDenial{
			{Reason: protocol.HelperDeniedRequest, Count: 1},
		})
	}
}

// TestHelperServerKindsStayApart proves that each kind gets its own
// credential only: an OpenTofu request for the git host gets no git token, a
// git request for the server host gets no job token, and the OpenTofu answer
// for the server host is the same with and without a git credential.
func TestHelperServerKindsStayApart(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name string
		cred gitCredential
		kind string
		host string
		want string
	}{
		{"opentofu for the git host", testGit(gitTestHost), "opentofu", gitTestHost, emptyAnswer},
		{"opentofu for the server host", testGit(gitTestHost), "opentofu", testHost, tokenAnswer},
		{"opentofu for the server host with no git credential", noGit(), "opentofu", testHost, tokenAnswer},
		{"git for the server host", testGit(gitTestHost), "git", testHost, emptyAnswer},
		{"git for the server host with no git credential", noGit(), "git", testHost, emptyAnswer},
		// A git credential for the server host itself never carries the job token.
		{"git for a credential on the server host", testGit(testHost), "git", testHost, gitTestAnswer},
		{"opentofu for a credential on the server host", testGit(testHost), "opentofu", testHost, tokenAnswer},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := testConfig(t, testTimeout)
			cfg.git = tc.cred

			_, path := startTestHelper(t, cfg)
			c := dialHelper(t, path)

			sendAll(c, gitRequest(t, tc.kind, tc.host))

			got := string(readReply(t, c))
			if got != tc.want {
				t.Fatalf("the answer = %q, want %q", got, tc.want)
			}

			if tc.kind == "opentofu" && strings.Contains(got, gitTestValue) {
				t.Fatal("an OpenTofu answer holds the git token")
			}

			if tc.kind == "git" && strings.Contains(got, testToken) {
				t.Fatal("a git answer holds the job token")
			}
		})
	}
}

// TestHelperServerNeedsAClock proves that a helper server with no clock does
// not start: it could not tell that the git credential expired.
func TestHelperServerNeedsAClock(t *testing.T) {
	t.Parallel()

	l, _ := listenSocket(t)
	cfg := testConfig(t, testTimeout)
	cfg.git = testGit(gitTestHost)
	cfg.now = nil

	s, err := startHelperWith(l, cfg)
	if s != nil || !errors.Is(err, errHelperConfig) || !strings.Contains(err.Error(), "no clock") {
		t.Fatalf("startHelperWith = %v, %v; want no server and an error with %q", s, err, "no clock")
	}
}

// errMaskFull is the error of a masker that holds no more values.
var errMaskFull = errors.New("the masker is full")

// recordMasker is a masker that records each added value. With fail set, Add
// fails. With onAdd set, Add calls it with the value before it records it.
type recordMasker struct {
	mu    sync.Mutex
	added [][]byte
	fail  bool
	onAdd func(value []byte)
}

func newRecordMasker() *recordMasker {
	return &recordMasker{mu: sync.Mutex{}, added: nil, fail: false, onAdd: nil}
}

func (m *recordMasker) Add(value []byte) error {
	if m.onAdd != nil {
		m.onAdd(value)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.fail {
		return errMaskFull
	}

	m.added = append(m.added, bytes.Clone(value))

	return nil
}

func (*recordMasker) Mask([]byte) error { return nil }

func (*recordMasker) Close() error { return nil }

// holds reports whether value was added.
func (m *recordMasker) holds(value string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, v := range m.added {
		if string(v) == value {
			return true
		}
	}

	return false
}

// serverGit returns the git credential that the server of these tests gives.
func serverGit() *protocol.GitCredential {
	return &protocol.GitCredential{
		Host:       gitTestHost,
		Repository: gitTestRepo,
		Username:   gitTestUser,
		Token:      gitTestValue,
		ExpiresAt:  gitClock().Add(time.Hour),
	}
}

// gitRun returns a phase run whose assignment has the git credential mode
// mode, whose clock is gitClock, and whose log goes to the returned buffer.
func gitRun(t *testing.T, mode string) (*phaseRun, *bytes.Buffer) {
	t.Helper()

	a := assignmentOf("", "")
	a.GitCredentials = mode

	r := guardRun(t, newGuardTransport(), a)
	r.now = gitClock

	logs := &bytes.Buffer{}
	r.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	return r, logs
}

// TestStepGitCredentialMode sends a valid git credential of the server
// straight to stepGitCredential under each mode of the assignment. Only the
// mode forge keeps it: an answer of the server cannot turn the mode on. The
// token is masked in each case, and no log line holds it.
//
// Removal test: remove the mode check of stepGitCredential, and each row but
// forge keeps the credential.
func TestStepGitCredentialMode(t *testing.T) {
	t.Parallel()

	rows := []struct {
		mode string
		kept bool
	}{
		{string(runner.GitCredentialsForge), true},
		{"", false},
		{string(runner.GitCredentialsNone), false},
		{string(runner.GitCredentialsCustom), false},
		{"FORGE", false},
		{"forge ", false},
		{"magic", false},
	}

	for _, tc := range rows {
		t.Run("mode "+tc.mode, func(t *testing.T) {
			t.Parallel()

			r, logs := gitRun(t, tc.mode)
			step := stepOf()
			mask := newRecordMasker()

			got, err := r.stepGitCredential(t.Context(), &step, serverGit(), mask)
			if err != nil {
				t.Fatalf("stepGitCredential: %v", err)
			}

			if got.held() != tc.kept {
				t.Fatalf("the credential is held = %v, want %v", got.held(), tc.kept)
			}

			if tc.kept && got != testGit(gitTestHost) {
				t.Fatalf("the credential = host %q, user %q, expiry %s; want the one of the server",
					got.host, got.username, got.expires)
			}

			wantLog := "dropped a git credential"
			if tc.kept {
				wantLog = ""
			}

			checkGitMaskedAndLogged(t, mask, logs, gitTestValue, wantLog)
		})
	}
}

// checkGitMaskedAndLogged fails the test unless the masks hold token, no log
// line holds the git token of the tests, and the log holds wantLog.
func checkGitMaskedAndLogged(t *testing.T, mask *recordMasker, logs *bytes.Buffer, token, wantLog string) {
	t.Helper()

	if token != "" && !mask.holds(token) {
		t.Fatal("the git token is not in the masks")
	}

	if strings.Contains(logs.String(), gitTestValue) {
		t.Fatal("a log line holds the git token")
	}

	if !strings.Contains(logs.String(), wantLog) {
		t.Fatalf("the log does not hold %q: %q", wantLog, logs.String())
	}
}

// TestStepGitCredentialNone proves that a server answer with no git
// credential gives none, and adds nothing to the masks.
func TestStepGitCredentialNone(t *testing.T) {
	t.Parallel()

	r, _ := gitRun(t, string(runner.GitCredentialsForge))
	step := stepOf()
	mask := newRecordMasker()

	got, err := r.stepGitCredential(t.Context(), &step, nil, mask)
	if err != nil || got.held() {
		t.Fatalf("stepGitCredential = held %v, %v; want no credential and no error", got.held(), err)
	}

	if len(mask.added) != 0 {
		t.Fatalf("the masks hold %d values, want 0", len(mask.added))
	}
}

// TestStepGitCredentialInvalid sends a hostile git credential straight to
// stepGitCredential in the mode forge, as if each check of the server had
// failed. The credential is dropped, the call returns no error, so the step
// still starts, and no log line holds the token.
//
// Removal test: remove the call of checkGitCredential, or one of its cases,
// and the row of that field keeps the credential.
func TestStepGitCredentialInvalid(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name   string
		change func(c *protocol.GitCredential)
	}{
		{"no host", func(c *protocol.GitCredential) { c.Host = "" }},
		{"a host with a user", func(c *protocol.GitCredential) { c.Host = "git@" + gitTestHost }},
		{"a host with a path", func(c *protocol.GitCredential) { c.Host = gitTestHost + "/acme" }},
		{"a host with a space", func(c *protocol.GitCredential) { c.Host = "git example.test" }},
		{"a host with a line break", func(c *protocol.GitCredential) { c.Host = gitTestHost + "\nhost=evil.test" }},
		{"a host that is not ASCII", func(c *protocol.GitCredential) { c.Host = "g\u0456t.example.test" }},
		{"a host that is too long", func(c *protocol.GitCredential) { c.Host = strings.Repeat("a", 262) }},
		{"no repository", func(c *protocol.GitCredential) { c.Repository = "" }},
		{"a repository with no owner", func(c *protocol.GitCredential) { c.Repository = "infra" }},
		{"a repository with a parent part", func(c *protocol.GitCredential) { c.Repository = "acme/../infra" }},
		{"a repository with a slash at the start", func(c *protocol.GitCredential) { c.Repository = "/acme/infra" }},
		{"a repository with a line break", func(c *protocol.GitCredential) { c.Repository = "acme/infra\nx" }},
		{"a repository that is a wildcard", func(c *protocol.GitCredential) { c.Repository = "acme/*" }},
		{"no user name", func(c *protocol.GitCredential) { c.Username = "" }},
		{"a user name with LF", func(c *protocol.GitCredential) { c.Username = "u\npassword=x" }},
		{"a user name with CR", func(c *protocol.GitCredential) { c.Username = "u\rx" }},
		{"a user name with NUL", func(c *protocol.GitCredential) { c.Username = "u\x00x" }},
		{"a user name with a colon", func(c *protocol.GitCredential) { c.Username = "u:x" }},
		{"a user name with an equals sign", func(c *protocol.GitCredential) { c.Username = "u=x" }},
		{"no token", func(c *protocol.GitCredential) { c.Token = "" }},
		{"a token with LF", func(c *protocol.GitCredential) { c.Token = gitTestValue + "\nhost=evil.test" }},
		{"a token with CR", func(c *protocol.GitCredential) { c.Token = gitTestValue + "\r" }},
		{"a token with NUL", func(c *protocol.GitCredential) { c.Token = gitTestValue + "\x00" }},
		{"a token with an escape", func(c *protocol.GitCredential) { c.Token = gitTestValue + "\x1b[2J" }},
		{"no expiry", func(c *protocol.GitCredential) { c.ExpiresAt = time.Time{} }},
		{"an expiry at the time of the launcher", func(c *protocol.GitCredential) { c.ExpiresAt = gitClock() }},
		{"an expiry in the past", func(c *protocol.GitCredential) { c.ExpiresAt = gitClock().Add(-time.Second) }},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r, logs := gitRun(t, string(runner.GitCredentialsForge))
			step := stepOf()
			mask := newRecordMasker()

			cred := serverGit()
			tc.change(cred)

			got, err := r.stepGitCredential(t.Context(), &step, cred, mask)
			if err != nil {
				t.Fatalf("stepGitCredential: %v, want no error: the step still starts", err)
			}

			if got.held() {
				t.Fatal("the launcher kept a credential that is not valid")
			}

			checkGitMaskedAndLogged(t, mask, logs, cred.Token, "dropped a git credential that is not valid")
		})
	}
}

func TestStepGitCredentialHost(t *testing.T) {
	t.Parallel()

	for _, host := range []string{":", "[]", "canary..test", "[::1]:bad", "[2001:db8::1]:443"} {
		r, logs := gitRun(t, string(runner.GitCredentialsForge))
		step := stepOf()
		mask := newRecordMasker()
		cred := serverGit()
		cred.Host = host

		got, err := r.stepGitCredential(t.Context(), &step, cred, mask)
		if err != nil || !mask.holds(cred.Token) || strings.Contains(logs.String(), cred.Token) {
			t.Fatal("expected a masked token and no error")
		}

		if host == "[2001:db8::1]:443" {
			if got != testGit(host) || logs.Len() != 0 {
				t.Fatal("the launcher did not keep the IPv6 credential unchanged")
			}

			continue
		}

		if got != noGit() || strings.Count(logs.String(), "the host is not a host name") != 1 ||
			strings.Contains(logs.String(), "canary") {
			t.Fatal("want no credential and one host warning without the input")
		}
	}
}

// TestStepGitCredentialMaskFails proves the fail-closed layer of the masks: a
// git token that the masker cannot hold stops the step before it starts, and
// the error does not hold the token.
//
// Removal test: remove the call of Add in stepGitCredential, and the call
// returns the credential with no error.
func TestStepGitCredentialMaskFails(t *testing.T) {
	t.Parallel()

	r, logs := gitRun(t, string(runner.GitCredentialsForge))
	step := stepOf()
	mask := newRecordMasker()
	mask.fail = true

	got, err := r.stepGitCredential(t.Context(), &step, serverGit(), mask)
	if !errors.Is(err, errMaskFull) || got.held() {
		t.Fatalf("stepGitCredential = held %v, %v; want no credential and the error of the masker", got.held(), err)
	}

	if strings.Contains(err.Error(), gitTestValue) || strings.Contains(logs.String(), gitTestValue) {
		t.Fatal("the error or the log holds the git token")
	}
}

// gitCredentialsTransport answers the credentials request with the job token
// of the tests and the git credential git. Each other request goes to the
// guard transport.
type gitCredentialsTransport struct {
	inner *guardTransport
	git   *protocol.GitCredential
}

func (c *gitCredentialsTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	if req.Path != protocol.PathSessionCredentials {
		resp, err := c.inner.Do(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("guard transport: %w", err)
		}

		return resp, nil
	}

	body, err := json.Marshal(protocol.CredentialsResponse{
		Withheld: nil,
		Token:    testToken, ExpiresAt: gitClock().Add(time.Hour), Files: nil, Git: c.git,
		Variables: nil, Values: nil, Secrets: nil, Profiles: nil,
	})
	if err != nil {
		return nil, fmt.Errorf("encode the credentials answer: %w", err)
	}

	return &session.Response{Status: 200, Body: body, RetryAfter: 0}, nil
}

// farGit returns the git credential of the server with an expiry that the
// real clock of a started helper server does not reach.
func farGit() *protocol.GitCredential {
	c := serverGit()
	c.ExpiresAt = farFuture()

	return c
}

// TestOpenToolHelperGitCredential runs openToolHelper against a server answer
// with a git credential and asks the started helper over the socket of the
// step. In the mode forge the helper answers the git credential for its host.
// In another mode, and for a credential that is not valid, the helper starts
// and answers no git credential. The git token is in the masks before the
// socket of the helper exists.
//
// Removal test: remove the call of stepGitCredential from openToolHelper and
// pass the credential of the server on, and the rows of the other modes and of
// the invalid credential get the token.
func TestOpenToolHelperGitCredential(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name string
		mode string
		git  func() *protocol.GitCredential
		want string
	}{
		{"mode forge", string(runner.GitCredentialsForge), farGit, gitTestAnswer},
		{"mode none", string(runner.GitCredentialsNone), farGit, emptyAnswer},
		{"mode empty", "", farGit, emptyAnswer},
		{"mode custom", string(runner.GitCredentialsCustom), farGit, emptyAnswer},
		{"mode forge and no credential", string(runner.GitCredentialsForge), func() *protocol.GitCredential {
			return nil
		}, emptyAnswer},
		{
			"mode forge and a user name with a line break",
			string(runner.GitCredentialsForge),
			func() *protocol.GitCredential {
				c := farGit()
				c.Username = "u\nhost=evil.test"

				return c
			},
			emptyAnswer,
		},
		{"mode forge and an expired credential", string(runner.GitCredentialsForge), func() *protocol.GitCredential {
			c := farGit()
			c.ExpiresAt = gitClock()

			return c
		}, emptyAnswer},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			socket, mask := openGitToolHelper(t, tc.mode, tc.git())

			if tc.git() != nil && !mask.holds(gitTestValue) {
				t.Fatal("the git token is not in the masks")
			}

			c := dialHelper(t, socket)
			sendAll(c, gitRequest(t, "git", gitTestHost))

			if got := readReply(t, c); string(got) != tc.want {
				t.Fatalf("the git answer = %q, want %q", got, tc.want)
			}

			// The OpenTofu path is the same in each row: the job token for the
			// server host, and never the git token.
			o := dialHelper(t, socket)
			sendAll(o, gitRequest(t, "opentofu", "dustpan.example.com"))

			if got := readReply(t, o); string(got) != tokenAnswer {
				t.Fatalf("the OpenTofu answer = %q, want %q", got, tokenAnswer)
			}
		})
	}
}

// openGitToolHelper runs openToolHelper for a tool step of an assignment with
// the git credential mode mode, against a server that answers the git
// credential git. It returns the path of the socket of the started helper and
// the masker of the step. The helper must start in each case: the step runs
// with or without a git credential. The masker fails the test when the socket
// exists before the git token is masked.
func openGitToolHelper(t *testing.T, mode string, git *protocol.GitCredential) (string, *recordMasker) {
	t.Helper()

	tr := newGuardTransport()
	a := assignmentOf("", "")
	a.GitCredentials = mode
	r := guardRun(t, tr, a)
	r.now = gitClock
	r.cfg.Client.Transport = &gitCredentialsTransport{inner: tr, git: git}
	r.identity = inProcessIdentity(t)
	r.stepDirPath = makeStepDir(t, pathDir(t), "s-0")

	socket := filepath.Join(r.stepDirPath, stepchild.HelperSocket)

	mask := newRecordMasker()
	mask.onAdd = func(value []byte) {
		if string(value) != gitTestValue {
			return
		}

		if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the socket of the helper exists before the git token is masked: %v", err)
		}
	}

	step := stepOf()
	step.Role = string(job.RoleTool)
	cmd := exec.CommandContext(t.Context(), "true")

	tool, err := r.openToolHelper(t.Context(), &step, cmd, mask)
	if err != nil || tool == nil {
		t.Fatalf("openToolHelper = %v, %v; want a helper: the step still starts", tool, err)
	}

	t.Cleanup(func() {
		if _, cerr := tool.server.Close(); cerr != nil {
			t.Logf("close the helper: %v", cerr)
		}
	})

	return socket, mask
}

var _ launcher.Masker = (*recordMasker)(nil)
