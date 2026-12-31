package runnerapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	// gitSecret is the value of the git token of these tests. It is not a
	// credential of any Git host.
	gitSecret   = "git-secret-value-0123456789abcdef"
	gitUser     = "x-access-token"
	gitHost     = "github.example.test"
	gitAddress  = "https://" + gitHost + "/acme/infra.git"
	gitTokenFor = 30 * time.Minute

	eventGitIssued  = "git-credential-issued"
	eventGitRefused = "git-credential-refused"
)

var (
	errForgeDown = errors.New("the forge of the test is down")
	errGitAudit  = errors.New("the audit store of the test refuses the entry of a git credential")
)

// modePools is a pool store that answers each pool with the git credential
// mode mode, as a pool that an operator set to that mode.
type modePools struct {
	runner.PoolStore

	mode runner.GitCredentialMode
}

func (p modePools) Pool(ctx context.Context, id string) (runner.Pool, error) {
	pool, err := p.PoolStore.Pool(ctx, id)
	if err != nil {
		return pool, fmt.Errorf("pool of the test: %w", err)
	}

	pool.GitCredentials.Mode = p.mode

	return pool, nil
}

// locationJobs is a job reader that answers the job of its reader with a
// changed code location. It sends a hostile location straight to the git
// credential path, as if the checks of the job start had failed.
type locationJobs struct {
	inner  runnerapi.JobReader
	change func(l *job.Location)
}

func (f locationJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	j, err := f.inner.Get(ctx, id)
	if err != nil {
		return job.Job{}, fmt.Errorf("job of the test: %w", err)
	}

	f.change(&j.Spec.Location)

	return j, nil
}

// fakeForge is the forge of the git credential tests. It implements the three
// methods that the path calls, and counts the calls of each. Any other method
// stops the test with a nil call, also SharedRepoToken: its token is of the
// server, and a step must never get it.
type fakeForge struct {
	forge.Forge

	caps      forge.Capabilities
	address   string
	addressOf error
	token     func(now time.Time) forge.Token
	tokenErr  error
	now       func() time.Time

	urlCalls   atomic.Int64
	tokenCalls atomic.Int64
	repos      sync.Map
	// expires holds the expiry of the last token, in Unix nanoseconds.
	expires atomic.Int64
}

func (f *fakeForge) Capabilities() forge.Capabilities { return f.caps }

func (f *fakeForge) GitURL(repo string) (string, error) {
	f.urlCalls.Add(1)
	f.repos.Store(repo, true)

	return f.address, f.addressOf
}

func (f *fakeForge) RepoToken(_ context.Context, repo string) (forge.Token, error) {
	f.tokenCalls.Add(1)
	f.repos.Store(repo, true)

	tok := f.token(f.now())
	f.expires.Store(tok.ExpiresAt.UnixNano())

	return tok, f.tokenErr
}

// askedOnly reports whether the path gave only the repository repo to the forge.
func (f *fakeForge) askedOnly(repo string) bool {
	only := true

	f.repos.Range(func(key, _ any) bool {
		only = only && key == repo

		return true
	})

	return only
}

// fakeForges opens the forge of the test. It records each call. The type
// parameter F is forge.Forge in each test: the port answers that interface.
type fakeForges[F forge.Forge] struct {
	forge   *fakeForge
	err     error
	nilPtr  bool
	nilFace bool
	// both makes Open answer the forge together with err.
	both bool

	mu    sync.Mutex
	calls []forgeOpen
}

// forgeOpen is one call of Open.
type forgeOpen struct {
	entry audit.Entry
	ns    namespace.Name
	id    string
}

func (f *fakeForges[F]) Open(_ context.Context, e audit.Entry, ns namespace.Name, id string) (F, error) {
	f.mu.Lock()
	f.calls = append(f.calls, forgeOpen{entry: e, ns: ns, id: id})
	f.mu.Unlock()

	var none F

	if f.err != nil && !f.both {
		return none, f.err
	}

	// The hostile answer of a service: no forge and no error.
	if f.nilFace {
		return none, nil
	}

	var opened forge.Forge = f.forge

	// The hostile answer of a service: a nil pointer in the interface.
	if f.nilPtr {
		var nilForge *fakeForge

		opened = nilForge
	}

	typed, ok := opened.(F)
	if !ok {
		return none, errForgeDown
	}

	return typed, f.err
}

func (f *fakeForges[F]) opened() []forgeOpen {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]forgeOpen(nil), f.calls...)
}

// scopedToken returns the token of a forge that works: it reads one
// repository and expires in gitTokenFor.
func scopedToken(now time.Time) forge.Token {
	return forge.Token{
		Username:  gitUser,
		Value:     []byte(gitSecret),
		ExpiresAt: now.Add(gitTokenFor),
		Scoped:    true,
		Kept:      false,
	}
}

// tokenWith returns a token function that changes the working token.
func tokenWith(change func(tok *forge.Token, now time.Time)) func(time.Time) forge.Token {
	return func(now time.Time) forge.Token {
		tok := scopedToken(now)
		change(&tok, now)

		return tok
	}
}

// gitIssueFailsAudit is an audit store that refuses the entry of a git
// credential that the server gives, and keeps each other entry.
type gitIssueFailsAudit struct {
	*testAudit
}

func (a gitIssueFailsAudit) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if holdsChange(e, "event", eventGitIssued) {
		return audit.Entry{}, errGitAudit
	}

	return a.testAudit.Append(ctx, fence, e)
}

// gitCase is one row of the git credential table. The zero value of each
// setting is the working state: a pool in the mode forge, a job with the code
// location acme/infra of the connection github, a connection with scoped
// tokens, an https address and a scoped token.
type gitCase struct {
	name string
	// mode replaces the mode forge of the pool when setMode is true.
	mode    runner.GitCredentialMode
	setMode bool
	// noForges leaves the opener of forge connections out of the handler.
	noForges bool
	location func(l *job.Location)
	openErr  error
	nilPtr   bool
	nilFace  bool
	// openBoth makes Open answer a working forge together with openErr.
	openBoth bool
	// caps replaces the capabilities of the connection when setCaps is true.
	caps      forge.Capabilities
	setCaps   bool
	address   string
	addressOf error
	token     func(now time.Time) forge.Token
	tokenErr  error
	auditDown bool

	// want is what the request must give.
	want gitWant
}

// gitWant is the result of a row.
type gitWant struct {
	// failed is true for a request that must fail with 5xx and no job token.
	failed bool
	// host is the host of the git credential of the answer, or empty when
	// the answer must hold none.
	host string
	// repository is the path of the repository on host. Empty means
	// acme/infra.
	repository string
	// reason is the reason code of the one denial entry, or empty when the
	// row must write none.
	reason string
	// opens and tokens are the numbers of calls of Open and RepoToken.
	opens  int
	tokens int64
}

// gitEnv is the environment of one row.
type gitEnv struct {
	*tokenEnv

	forges *fakeForges[forge.Forge]
}

// newGitEnv builds the environment of the row tc: a launcher holds the claim
// of a phase of a real job, and the handler has the fakes of the row.
func newGitEnv(t *testing.T, tc *gitCase, changes ...func(*runnerapi.Config)) *gitEnv {
	t.Helper()

	f := &fakeForge{
		Forge: nil, caps: forge.Capabilities{forge.CapGitAccess, forge.CapRepoToken},
		address: gitAddress, addressOf: tc.addressOf, token: scopedToken, tokenErr: tc.tokenErr, now: nil,
		urlCalls: atomic.Int64{}, tokenCalls: atomic.Int64{}, repos: sync.Map{}, expires: atomic.Int64{},
	}

	if tc.setCaps {
		f.caps = tc.caps
	}

	if tc.address != "" {
		f.address = tc.address
	}

	if tc.token != nil {
		f.token = tc.token
	}

	forges := &fakeForges[forge.Forge]{
		forge: f, err: tc.openErr, nilPtr: tc.nilPtr, nilFace: tc.nilFace, both: tc.openBoth,
		mu: sync.Mutex{}, calls: nil,
	}

	mode := runner.GitCredentialsForge
	if tc.setMode {
		mode = tc.mode
	}

	changes = append(changes, func(cfg *runnerapi.Config) {
		f.now = cfg.Now
		cfg.Pools = modePools{PoolStore: cfg.Pools, mode: mode}

		if !tc.noForges {
			cfg.Forges = forges
		}

		if tc.location != nil {
			cfg.Jobs = locationJobs{inner: cfg.Jobs, change: tc.location}
		}

		if tc.auditDown {
			written, ok := cfg.Audit.(*testAudit)
			if !ok {
				t.Fatal("the audit store of the environment is not the test store")
			}

			cfg.Audit = gitIssueFailsAudit{testAudit: written}
		}
	})

	s := newTokenEnv(t, 0, 0, changes...)
	if f.now == nil {
		t.Fatal("the environment has no clock")
	}

	s.launch()

	return &gitEnv{tokenEnv: s, forges: forges}
}

// gitEntries returns the entries of event that the handler appended.
func (s *gitEnv) gitEntries(event string) []audit.Entry {
	s.t.Helper()

	return entriesOfEvent(s.t, event, func() (audit.Listing, error) {
		return s.audit.List(s.t.Context(), namespace.Name("acme"), tokenAuditPage())
	})
}

// gitCases returns the rows of the table. Each row sends one hostile state
// straight to one check of the path, with every other check in its working
// state.
func gitCases() []gitCase {
	refused := func(reason string, opens int) gitWant {
		return gitWant{failed: false, host: "", repository: "", reason: reason, opens: opens, tokens: 0}
	}
	failed := func(tokens int64) gitWant {
		return gitWant{failed: true, host: "", repository: "", reason: "", opens: 1, tokens: tokens}
	}

	var rows []gitCase

	add := func(name string, want gitWant, set func(c *gitCase)) {
		var c gitCase

		c.name, c.want = name, want
		set(&c)
		rows = append(rows, c)
	}

	// The working state, and the host of an address with a port.
	add(
		"a scoped token",
		gitWant{failed: false, host: gitHost, repository: "", reason: "", opens: 1, tokens: 1},
		func(*gitCase) {},
	)
	add(
		"an address with a port",
		gitWant{failed: false, host: gitHost + ":8443", repository: "", reason: "", opens: 1, tokens: 1},
		func(c *gitCase) { c.address = "https://" + gitHost + ":8443/acme/infra.git" },
	)
	add("an address with a path before the repository",
		gitWant{failed: false, host: gitHost, repository: "git/acme/infra", reason: "", opens: 1, tokens: 1},
		func(c *gitCase) { c.address = "https://" + gitHost + "/git/acme/infra.git" })
	add("an address with no suffix",
		gitWant{failed: false, host: gitHost, repository: "", reason: "", opens: 1, tokens: 1},
		func(c *gitCase) { c.address = "https://" + gitHost + "/acme/infra" })
	// The clock of the handler has millisecond precision, so the row stays one
	// second below the limit of one hour.
	add("a token that expires in one hour less one second",
		gitWant{failed: false, host: gitHost, repository: "", reason: "", opens: 1, tokens: 1},
		func(c *gitCase) {
			c.token = tokenWith(
				func(tok *forge.Token, now time.Time) { tok.ExpiresAt = now.Add(time.Hour - time.Second) },
			)
		})

	// Layer 1: the mode of the pool.
	for _, mode := range []runner.GitCredentialMode{
		runner.GitCredentialsNone, runner.GitCredentialsCustom, "", "FORGE", "forge ", "magic",
	} {
		add(fmt.Sprintf("mode %q", mode), refused("", 0), func(c *gitCase) { c.mode, c.setMode = mode, true })
	}

	// Layer 2: the opener and the code location.
	add("no opener of forge connections", refused("git-no-location", 0), func(c *gitCase) { c.noForges = true })
	add("a job with no code location", refused("git-no-location", 0), func(c *gitCase) {
		c.location = func(l *job.Location) { l.Connection, l.Repository, l.Ref, l.Directory, l.Revision = "", "", "", "", "" }
	})
	add("a location with no connection", refused("git-no-location", 0), func(c *gitCase) {
		c.location = func(l *job.Location) { l.Connection = "" }
	})
	add("a location with no repository", refused("git-no-location", 0), func(c *gitCase) {
		c.location = func(l *job.Location) { l.Repository = "" }
	})

	// Layer 3: the repository is a repository path of the connection.
	for name, repo := range map[string]string{
		"an https address":             "https://github.com/acme/infra",
		"an https address with .git":   "https://" + gitHost + "/acme/infra.git",
		"an ssh address":               "ssh://git@github.com/acme/infra.git",
		"an scp-like address":          "git@github.com:acme/infra.git",
		"an address with a user":       fakecred.URL("https", "ada", "secret", "github.com", "/acme/infra"),
		"an address with no scheme":    "//evil.example.test/acme/infra",
		"a file address":               "file:///etc/passwd",
		"one part":                     "infra",
		"a leading slash":              "/acme/infra",
		"an empty part":                "acme//infra",
		"a parent part":                "acme/../other/infra",
		"a query":                      "acme/infra?ref=x",
		"a line break":                 "acme/infra\nevil/infra",
		"a space":                      "acme/in fra",
		"a letter that is not ASCII":   "acme/infr\u0430",
		"a path longer than the limit": "acme/" + strings.Repeat("a", 1024),
	} {
		add("a repository that is "+name, refused("git-not-a-connection-repository", 0), func(c *gitCase) {
			c.location = func(l *job.Location) { l.Repository = repo }
		})
	}

	// Layer 4: the connection.
	add("a connection that does not exist", refused("git-connection-refused", 1),
		func(c *gitCase) { c.openErr = forge.ErrConnectionNotFound })
	add("a connection that the server may not use", refused("git-connection-refused", 1),
		func(c *gitCase) { c.openErr = fmt.Errorf("%w: %w", forge.ErrAuth, forge.ErrInstallationNotAssigned) })
	add("an open that finds the forge down", failed(0), func(c *gitCase) { c.openErr = forge.ErrUnavailable })
	add("an open that fails", failed(0), func(c *gitCase) { c.openErr = errForgeDown })
	add("an open that ends with the context", failed(0), func(c *gitCase) { c.openErr = context.DeadlineExceeded })
	add("an open whose error wraps a not-found of the protocol", failed(0),
		func(c *gitCase) { c.openErr = fmt.Errorf("%w: hostile wrap", runner.ErrNotFound) })
	add("an open that gives a forge and an error", failed(0),
		func(c *gitCase) { c.openErr, c.openBoth = errForgeDown, true })
	add("an open that gives a nil pointer", failed(0), func(c *gitCase) { c.nilPtr = true })
	add("an open that gives no forge", failed(0), func(c *gitCase) { c.nilFace = true })

	// Layer 5: a connection with no scoped token never asks for a token.
	add("a connection with no capability", refused("git-token-not-scoped", 1),
		func(c *gitCase) { c.caps, c.setCaps = nil, true })
	add("a token connection", refused("git-token-not-scoped", 1),
		func(c *gitCase) { c.caps, c.setCaps = forge.Capabilities{forge.CapGitAccess}, true })

	// Layer 6: the git address.
	for name, address := range map[string]string{
		"plain http":                   "http://" + gitHost + "/acme/infra.git",
		"ssh":                          "ssh://" + gitHost + "/acme/infra.git",
		"an address with a user":       fakecred.URL("https", "ada", "secret", gitHost, "/acme/infra.git"),
		"an address with a name":       "https://ada@" + gitHost + "/acme/infra.git",
		"an address with no host":      "https:///acme/infra.git",
		"an address with only a port":  "https://:8443/acme/infra.git",
		"an address with no scheme":    gitHost + "/acme/infra.git",
		"an opaque address":            "https:" + gitHost,
		"not an address":               "::not an address::",
		"a host with a space":          "https://git hub.example.test/acme/infra.git",
		"a host that is not ASCII":     "https://g\u0456thub.example.test/acme/infra.git",
		"an address with a query":      gitAddress + "?x=/acme/infra",
		"an address with a fragment":   gitAddress + "#x",
		"an address with no path":      "https://" + gitHost,
		"an address with a slash":      "https://" + gitHost + "/",
		"another repository":           "https://" + gitHost + "/acme/other.git",
		"a longer owner":               "https://" + gitHost + "/xacme/infra.git",
		"an encoded slash":             "https://" + gitHost + "/x%2Facme/infra.git",
		"an encoded parent part":       "https://" + gitHost + "/%2e%2e/acme/infra.git",
		"a parent part":                "https://" + gitHost + "/x/../acme/infra.git",
		"an empty part":                "https://" + gitHost + "//acme/infra.git",
		"a host longer than the limit": "https://" + strings.Repeat("a", 262) + "/acme/infra.git",
	} {
		add("a git address that is "+name, refused("git-address-invalid", 1), func(c *gitCase) { c.address = address })
	}

	add("a git address that the forge refuses", refused("git-address-invalid", 1),
		func(c *gitCase) { c.addressOf = forge.ErrInvalid })

	// Layer 7: the token call.
	for name, err := range map[string]error{
		"a repository that does not exist": forge.ErrNotFound,
		"a credential that is refused":     forge.ErrAuth,
		"no support":                       forge.ErrUnsupported,
		"an invalid request":               fmt.Errorf("%w: hostile", forge.ErrInvalid),
	} {
		want := refused("git-token-refused", 1)
		want.tokens = 1

		add("a token call with "+name, want, func(c *gitCase) { c.tokenErr = err })
	}

	for name, err := range map[string]error{
		"the forge down":              forge.ErrUnavailable,
		"a rate limit":                forge.Unavailable(time.Minute, "rate limit"),
		"an unknown error":            errForgeDown,
		"a canceled context":          context.Canceled,
		"a not-found of the protocol": fmt.Errorf("%w: hostile wrap", runner.ErrNotFound),
	} {
		add("a token call with "+name, failed(1), func(c *gitCase) { c.tokenErr = err })
	}

	// Layer 8: the token itself.
	for name, change := range map[string]func(tok *forge.Token, now time.Time){
		"not scoped":                           func(tok *forge.Token, _ time.Time) { tok.Scoped = false },
		"with no expiry":                       func(tok *forge.Token, _ time.Time) { tok.ExpiresAt = time.Time{} },
		"expired":                              func(tok *forge.Token, now time.Time) { tok.ExpiresAt = now.Add(-time.Second) },
		"valid for two hours":                  func(tok *forge.Token, now time.Time) { tok.ExpiresAt = now.Add(2 * time.Hour) },
		"valid for one hour and a minute":      func(tok *forge.Token, now time.Time) { tok.ExpiresAt = now.Add(61 * time.Minute) },
		"with no user name":                    func(tok *forge.Token, _ time.Time) { tok.Username = "" },
		"with CR in the user name":             func(tok *forge.Token, _ time.Time) { tok.Username = "u\rx" },
		"with LF in the user name":             func(tok *forge.Token, _ time.Time) { tok.Username = "u\nhost=evil.test" },
		"with NUL in the user name":            func(tok *forge.Token, _ time.Time) { tok.Username = "u\x00x" },
		"with a colon in the user name":        func(tok *forge.Token, _ time.Time) { tok.Username = "u:x" },
		"with an equals sign in the user name": func(tok *forge.Token, _ time.Time) { tok.Username = "u=x" },
		"with no value":                        func(tok *forge.Token, _ time.Time) { tok.Value = nil },
		"with CR in the value":                 func(tok *forge.Token, _ time.Time) { tok.Value = []byte(gitSecret + "\r") },
		"with LF in the value":                 func(tok *forge.Token, _ time.Time) { tok.Value = []byte(gitSecret + "\nhost=evil.test") },
		"with NUL in the value":                func(tok *forge.Token, _ time.Time) { tok.Value = []byte(gitSecret + "\x00") },
		"with a space in the value":            func(tok *forge.Token, _ time.Time) { tok.Value = []byte(gitSecret + " x") },
		"with a letter that is not ASCII in the value": func(tok *forge.Token, _ time.Time) {
			tok.Value = []byte(gitSecret + "\u00e9")
		},
		"with a right-to-left override in the user name": func(tok *forge.Token, _ time.Time) {
			tok.Username = "u\u202ex"
		},
	} {
		want := refused("git-token-not-scoped", 1)
		want.tokens = 1

		add("a token "+name, want, func(c *gitCase) { c.token = tokenWith(change) })
	}

	// Layer 9: a credential with no entry is not given.
	add("an entry that cannot be written", failed(1), func(c *gitCase) { c.auditDown = true })

	return rows
}

// TestGitCredential sends each hostile state straight to its check of the git
// credential path of the credentials request. A pool in the mode forge gets a
// token for the repository of the code location of the job only. A refusal
// gives no git credential, one denial entry and the job token, so the step
// runs. A forge that does not answer fails the request with no job token. The
// token is in the one field of the answer and in no entry, log line or error.
func TestGitCredential(t *testing.T) {
	t.Parallel()

	for _, tc := range gitCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newGitEnv(t, &tc)

			status, body := s.ask("plan")

			if tc.want.failed {
				checkGitFailed(t, s, status, body)
			} else {
				checkGitAnswer(t, s, &tc, status, body)
			}

			checkGitCalls(t, s, &tc)
			checkGitEntries(t, s, &tc)
			inAnswer := 0
			if tc.want.host != "" {
				inAnswer = 1
			}

			checkGitSecretStaysIn(t, s, body, inAnswer)
		})
	}
}

// TestGitCredentialPassesTheWaitOn fails the call of the forge with a time to
// wait. The launcher gets that time, in seconds and rounded up, and no text of
// the forge.
func TestGitCredentialPassesTheWaitOn(t *testing.T) {
	t.Parallel()

	spent := func(wait time.Duration) error {
		return fmt.Errorf("%w: %w", forge.ErrAppBudget, forge.Unavailable(wait, "hostile text"))
	}

	for name, tt := range map[string]struct {
		fail   func(c *gitCase)
		status int
		header string
	}{
		"the budget of the app": {
			func(c *gitCase) { c.tokenErr = spent(42 * time.Second) }, http.StatusServiceUnavailable, "42",
		},
		"a part of a second": {
			func(c *gitCase) { c.tokenErr = spent(41*time.Second + time.Millisecond) }, http.StatusServiceUnavailable, "42",
		},
		"a wait of the open": {
			func(c *gitCase) { c.openErr = spent(time.Minute) }, http.StatusServiceUnavailable, "60",
		},
		"a forge that gave no time": {
			func(c *gitCase) { c.tokenErr = forge.ErrUnavailable }, http.StatusInternalServerError, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var tc gitCase

			tt.fail(&tc)

			s := newGitEnv(t, &tc)
			status, body := s.ask("plan")
			checkGitFailed(t, s, status, body)

			if got := s.last.Load().Get("Retry-After"); status != tt.status || got != tt.header {
				t.Errorf("credentials = %d with Retry-After %q, want %d and %q", status, got, tt.status, tt.header)
			}

			var answer protocol.Error

			decode(t, body, &answer)

			if answer.Code != protocol.ErrorUnavailable || strings.Contains(string(body), "hostile") {
				t.Errorf("the answer = %s, want the code %s and no text of the forge", body, protocol.ErrorUnavailable)
			}
		})
	}
}

// checkGitFailed checks the answer of a request that the forge failed: 5xx, no
// job token issued, and one failure entry.
func checkGitFailed(t *testing.T, s *gitEnv, status int, body []byte) {
	t.Helper()

	if status < http.StatusInternalServerError {
		t.Fatalf("credentials = %d %s, want 5xx", status, body)
	}

	if strings.Contains(string(body), jobtoken.SecretPrefix) {
		t.Errorf("the answer of a failed request holds a job token: %s", body)
	}

	if n := len(issuedEntries(t, s.tokenEnv)); n != 0 {
		t.Errorf("the token service issued %d job tokens, want 0", n)
	}

	failed := s.gitEntries("credentials-failed")
	if len(failed) != 1 {
		t.Fatalf("the failure wrote %d entries, want 1", len(failed))
	}

	if failed[0].Outcome != audit.OutcomeFailure || failed[0].JobID != string(s.job.ID) {
		t.Errorf("failure entry = %+v, want the outcome failure and the job", failed[0])
	}
}

// checkGitAnswer checks the answer of a request that passes: the job token,
// and the git credential or none.
func checkGitAnswer(t *testing.T, s *gitEnv, tc *gitCase, status int, body []byte) {
	t.Helper()

	if status != http.StatusOK {
		t.Fatalf("credentials = %d %s, want 200: the step runs with or without a git credential", status, body)
	}

	var resp protocol.CredentialsResponse

	decode(t, body, &resp)

	if !strings.HasPrefix(resp.Token, jobtoken.SecretPrefix) {
		t.Errorf("job token = %q, want a %s secret", resp.Token, jobtoken.SecretPrefix)
	}

	if n := len(issuedEntries(t, s.tokenEnv)); n != 1 {
		t.Errorf("the token service issued %d job tokens, want 1", n)
	}

	if tc.want.host == "" {
		if resp.Git != nil || strings.Contains(string(body), `"git"`) {
			t.Fatalf("the answer holds a git credential for host %q, want none", resp.Git.Host)
		}

		return
	}

	if resp.Git == nil {
		t.Fatalf("the answer holds no git credential: %s", body)
	}

	checkGitCredentialOf(t, s, tc, resp.Git)
}

// checkGitCredentialOf checks the fields of the git credential of an answer.
func checkGitCredentialOf(t *testing.T, s *gitEnv, tc *gitCase, git *protocol.GitCredential) {
	t.Helper()

	repository := tc.want.repository
	if repository == "" {
		repository = "acme/infra"
	}

	if git.Repository != repository {
		t.Errorf("repository of the git credential = %q, want %q", git.Repository, repository)
	}

	expires := time.Unix(0, s.forges.forge.expires.Load())
	if git.Host != tc.want.host || git.Username != gitUser || git.Token != gitSecret ||
		!git.ExpiresAt.Equal(expires) {
		t.Errorf("git credential = host %q, user %q, expiry %s; want %q, %q, %s and the token",
			git.Host, git.Username, git.ExpiresAt, tc.want.host, gitUser, expires)
	}
}

// checkGitCalls checks what the path asked the forge: the connection of the
// code location in the namespace of the claim, the repository of the code
// location only, and the number of token calls.
func checkGitCalls(t *testing.T, s *gitEnv, tc *gitCase) {
	t.Helper()

	opened := s.forges.opened()
	if len(opened) != tc.want.opens {
		t.Fatalf("Open ran %d times, want %d", len(opened), tc.want.opens)
	}

	for i := range opened {
		o := &opened[i]
		if o.ns != "acme" || o.id != "github" || o.entry.JobID != string(s.job.ID) || o.entry.Subject != s.l.id {
			t.Errorf(
				"Open got namespace %q, connection %q, job %q, subject %q; want acme, github, the job and the session",
				o.ns,
				o.id,
				o.entry.JobID,
				o.entry.Subject,
			)
		}
	}

	f := s.forges.forge
	if n := f.tokenCalls.Load(); n != tc.want.tokens {
		t.Errorf("RepoToken ran %d times, want %d", n, tc.want.tokens)
	}

	if !f.askedOnly("acme/infra") {
		t.Error("the forge got another repository than the one of the code location")
	}
}

// checkGitEntries checks the entries of the row: one issue entry for a
// credential, one denial entry with the reason code for a refusal, and none
// for a pool in another mode.
func checkGitEntries(t *testing.T, s *gitEnv, tc *gitCase) {
	t.Helper()

	issued, denied := s.gitEntries(eventGitIssued), s.gitEntries(eventGitRefused)

	wantIssued, wantDenied := 0, 0
	if tc.want.host != "" {
		wantIssued = 1
	}

	if tc.want.reason != "" {
		wantDenied = 1
	}

	if len(issued) != wantIssued || len(denied) != wantDenied {
		t.Fatalf("entries = %d issued and %d refused, want %d and %d", len(issued), len(denied), wantIssued, wantDenied)
	}

	if wantDenied == 1 {
		e := denied[0]
		checkDenial(t, e, s.l.id, string(s.job.ID), tc.want.reason)

		if e.Reason != tc.want.reason || e.JobID != string(s.job.ID) {
			t.Errorf("denial entry = reason %q, job %q; want %q and the job", e.Reason, e.JobID, tc.want.reason)
		}
	}

	if wantIssued == 1 {
		checkGitIssueEntry(t, s, &issued[0], tc.want.host)
	}
}

// checkGitIssueEntry checks the entry of a git credential that the server
// gave: the job, the session, the unit, the step, the host, the repository,
// the connection and the expiry, and no user name.
func checkGitIssueEntry(t *testing.T, s *gitEnv, e *audit.Entry, host string) {
	t.Helper()

	expires := time.Unix(0, s.forges.forge.expires.Load()).UTC().Format(time.RFC3339)

	if e.Outcome != audit.OutcomeSuccess || e.JobID != string(s.job.ID) || e.Subject != s.l.id ||
		e.Object != s.unit.String() {
		t.Errorf("issue entry = %+v, want success, the job, the session and the unit", *e)
	}

	for key, want := range map[string]string{
		"step": "plan", "host": host, "repository": "acme/infra", "connection": "github",
		"expiresAt": expires,
	} {
		if !holdsChange(*e, key, want) {
			t.Errorf("the issue entry names no %s %q: %+v", key, want, e.Changes)
		}
	}

	if strings.Contains(fmt.Sprintf("%+v", *e), gitUser) {
		t.Error("the issue entry holds the user name of the token")
	}
}

// checkGitSecretStaysIn checks that the git token is in the answer want
// times, and in no entry and no log line.
func checkGitSecretStaysIn(t *testing.T, s *gitEnv, body []byte, want int) {
	t.Helper()

	if n := strings.Count(string(body), gitSecret); n != want {
		t.Errorf("the answer holds the git token %d times, want %d", n, want)
	}

	if strings.Contains(s.logs.String(), gitSecret) {
		t.Error("a log line holds the git token")
	}

	for _, list := range []func() (audit.Listing, error){
		func() (audit.Listing, error) {
			return s.audit.List(t.Context(), namespace.Name("acme"), tokenAuditPage())
		},
		func() (audit.Listing, error) {
			return s.store.audit.List(t.Context(), namespace.Name("acme"), tokenAuditPage())
		},
	} {
		got, err := list()
		if err != nil {
			t.Fatalf("list audit entries: %v", err)
		}

		for i := range got.Entries {
			if strings.Contains(fmt.Sprintf("%+v", got.Entries[i]), gitSecret) {
				t.Errorf("an audit entry holds the git token: event %v", got.Entries[i].Changes)
			}
		}
	}

	opened := s.forges.opened()
	for i := range opened {
		if strings.Contains(fmt.Sprintf("%+v", opened[i].entry), gitSecret) {
			t.Error("the entry of Open holds the git token")
		}
	}
}

// TestGitCredentialRefusalEntryAppendFails proves that a refusal stays when
// its entry cannot be written: the step gets the job token and no git
// credential, and the handler logs the failed append.
func TestGitCredentialRefusalEntryAppendFails(t *testing.T) {
	t.Parallel()

	f := &fakeForges[forge.Forge]{
		forge: nil, err: forge.ErrConnectionNotFound, nilPtr: false, nilFace: false, both: false,
		mu: sync.Mutex{}, calls: nil,
	}

	s := newTokenEnv(t, 0, 0, func(cfg *runnerapi.Config) {
		cfg.Pools = modePools{PoolStore: cfg.Pools, mode: runner.GitCredentialsForge}
		cfg.Forges = f
		cfg.Audit = new(appendFailsAudit)
	})
	s.launch()

	status, body := s.ask("plan")
	if status != http.StatusOK {
		t.Fatalf("credentials = %d %s, want 200", status, body)
	}

	var resp protocol.CredentialsResponse

	decode(t, body, &resp)

	if resp.Git != nil || !strings.HasPrefix(resp.Token, jobtoken.SecretPrefix) {
		t.Fatalf("answer = %s, want the job token and no git credential", body)
	}

	if !strings.Contains(s.logs.String(), "audit append failed") {
		t.Error("the handler logged no failed append")
	}

	if !strings.Contains(s.logs.String(), "git credential refused") ||
		!strings.Contains(s.logs.String(), "git-connection-refused") {
		t.Error("the handler logged no refusal with its reason")
	}
}

// TestGitCredentialSweep proves that the phase of a sweep gets no git
// credential, also from a pool in the mode forge, and that the path does not
// ask the forge.
//
// Removal test: remove the sweep check of gitCredential, and the path opens
// the connection.
func TestGitCredentialSweep(t *testing.T) {
	t.Parallel()

	var tc gitCase

	s := newGitEnv(t, &tc)

	given, err := runnerapi.GitCredentialOfSweep(t.Context(), s.handler, &s.job)
	if given || err != nil {
		t.Fatalf("git credential of a sweep = given %v, %v; want no credential and no failure", given, err)
	}

	if n := len(s.forges.opened()); n != 0 {
		t.Fatalf("Open ran %d times for a sweep, want 0", n)
	}

	if n := len(s.gitEntries(eventGitIssued)) + len(s.gitEntries(eventGitRefused)); n != 0 {
		t.Fatalf("a sweep wrote %d entries of a git credential, want 0", n)
	}
}

// TestGitCredentialNoAuditStore proves the fail-closed check of the entry of
// a git credential on its own: a handler with no audit store gives no git
// credential and no job token, and the request fails.
//
// Removal test: remove the check of the audit store in recordGitIssued, and
// the request stops with a nil call.
func TestGitCredentialNoAuditStore(t *testing.T) {
	t.Parallel()

	var tc gitCase

	s := newGitEnv(t, &tc)

	runnerapi.DropAudit(s.handler)

	status, body := s.ask("plan")
	if status < http.StatusInternalServerError {
		t.Fatalf("credentials with no audit store = %d %s, want 5xx", status, body)
	}

	if strings.Contains(string(body), gitSecret) || strings.Contains(string(body), jobtoken.SecretPrefix) {
		t.Fatalf("the answer of a failed request holds a token: %s", body)
	}

	if n := len(issuedEntries(t, s.tokenEnv)); n != 0 {
		t.Fatalf("the token service issued %d job tokens, want 0", n)
	}
}

const otherCredentialJob = "job-canary-other"

type credentialJobs struct {
	runnerapi.JobReader

	other atomic.Bool
}

func (f *credentialJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	j, err := f.JobReader.Get(ctx, id)
	if err != nil {
		return job.Job{}, fmt.Errorf("read test job: %w", err)
	}

	if f.other.Load() {
		j.ID = otherCredentialJob
	}

	return j, nil
}

func TestGitCredentialClaimJob(t *testing.T) {
	t.Parallel()

	var jobs credentialJobs
	var probe starterProbe
	var tc gitCase

	s := newGitEnv(t, &tc, func(cfg *runnerapi.Config) {
		jobs.JobReader, cfg.Jobs = cfg.Jobs, &jobs
		probe.StarterRecords, cfg.Starters = cfg.Starters, &probe
		probe.Store = &fakeJobTokenStore{matches: nil}
		cfg.JobTokens = jobtoken.NewService(&probe, cfg.Now)
	})

	jobs.other.Store(true)
	before, err := s.audit.List(t.Context(), "acme", tokenAuditPage())
	if err != nil {
		t.Fatal(err)
	}

	status, body := s.ask("plan")
	want, err := json.Marshal(protocol.Error{
		Code: protocol.ErrorClaimLost, Message: runner.ErrClaimLost.Error(), Supported: "",
	})
	if err != nil {
		t.Fatal(err)
	}

	if status != http.StatusConflict || strings.TrimSpace(string(body)) != string(want) {
		t.Errorf("credentials for another job returned status %d, want 409 with only the claim-lost error", status)
	}

	if probe.reads.Load() != 0 || probe.issues.Load() != 0 || s.forges.forge.urlCalls.Load() != 0 {
		t.Error("another job reached the starter, job token store or Git address lookup")
	}

	checkGitCalls(t, s, &tc)
	checkClaimJobAudit(t, s, len(before.Entries))

	// Repeat the same request with only the job ID restored.
	jobs.other.Store(false)
	status, _ = s.ask("plan")
	if status != http.StatusOK || probe.reads.Load() != 1 || probe.issues.Load() != 1 {
		t.Errorf("matching job returned status %d, want 200 with one starter read and one job token", status)
	}

	tc.want.opens, tc.want.tokens = 1, 1
	checkGitCalls(t, s, &tc)
}

func checkClaimJobAudit(t *testing.T, s *gitEnv, before int) {
	t.Helper()

	after, err := s.audit.List(t.Context(), "acme", tokenAuditPage())
	if err != nil {
		t.Fatal(err)
	}

	if n := len(after.Entries) - before; n != 1 {
		t.Fatalf("credentials wrote %d entries, want one refusal", n)
	}

	e := after.Entries[before]
	checkDenial(t, e, s.l.id, string(s.job.ID), "claim-lost")

	rule := runner.AuditRules()[runner.EventCredentialsIssued]
	if e.Namespace != "acme" || e.Object != identity.NamespaceObject("acme").String() ||
		e.Action != string(rule.Action) || e.Kind != audit.KindChange {
		t.Error("want a credentials change for the namespace acme")
	}

	if e.Reason != "claim-lost" || len(e.Changes) != 3 || !holdsChange(e, "event", "credentials-refused") {
		t.Error("want a credentials-refused entry in acme with reason claim-lost")
	}

	if strings.Contains(fmt.Sprintf("%+v", e), otherCredentialJob) ||
		strings.Contains(s.logs.String(), otherCredentialJob) {
		t.Error("the audit entry or log names the other job")
	}
}
