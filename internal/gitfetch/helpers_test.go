package gitfetch_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/gitfetch"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// The values of the request of a test, and of the fakes.
const (
	testConnection = "conn-1"
	testRepository = "acme/infra"
	testUser       = "x-access-token"
	testFailover   = 7
	loopback       = "127.0.0.1"
)

// testNamespace is the namespace of the request of a test.
const testNamespace namespace.Name = "team-a"

// The classes of an error of the port source.Fetcher.
const (
	classOK       = "ok"
	classInvalid  = "invalid"
	classFailed   = "failed"
	classTooLarge = "too-large"
	classRetry    = "retry"
)

// fakeToken returns the token of the fake forge. The parts are joined at
// run time, so the source holds no text that looks like a real secret.
func fakeToken() string {
	return "Tk9" + "-fetch-" + "secret" + "-77q"
}

// testNow is the time of the audit entries of a test.
func testNow() time.Time {
	return time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
}

// classOf returns the class of err for the durable fetch: the sentinels of
// the port that err matches, or classRetry for an error that can pass.
func classOf(err error) string {
	if err == nil {
		return classOK
	}

	var parts []string

	for _, s := range []struct {
		name string
		err  error
	}{
		{classInvalid, portsource.ErrInvalid},
		{classFailed, source.ErrFetchFailed},
		{classTooLarge, source.ErrTooLarge},
	} {
		if errors.Is(err, s.err) {
			parts = append(parts, s.name)
		}
	}

	if len(parts) == 0 {
		return classRetry
	}

	return strings.Join(parts, "+")
}

// repoNamePattern is the form of a repository name that the fake forge
// takes: owner/name, as the adapters of the Forge port ask.
var repoNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*/[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

// fakeForge is a forge connection with the methods that a fetch uses. Every
// other method of the port panics on the nil interface, so a fetch never takes
// the token of a runner step from RepoToken.
type fakeForge struct {
	forge.Forge

	mu sync.Mutex
	// base is the address of the Git host, such as https://example.com:4000,
	// with the path prefix of its repositories.
	base string
	// lower makes GitURL answer the name in lowercase letters.
	lower bool
	// fixed, when not empty, is the answer of GitURL for every name.
	fixed    string
	urlErr   error
	token    forge.Token
	tokenErr error
	asked    []string
	// dropped holds the calls of DropSharedToken: the name and the token.
	dropped []string
	// renewed, when not nil, is the token after a call of DropSharedToken.
	renewed  *forge.Token
	urlCalls int
}

func newFakeForge() *fakeForge {
	return &fakeForge{
		Forge:  nil,
		mu:     sync.Mutex{},
		base:   "",
		lower:  false,
		fixed:  "",
		urlErr: nil,
		token: forge.Token{
			Username:  testUser,
			Value:     []byte(fakeToken()),
			ExpiresAt: time.Time{},
			Scoped:    false,
			Kept:      false,
		},
		tokenErr: nil,
		asked:    nil,
		dropped:  nil,
		renewed:  nil,
		urlCalls: 0,
	}
}

// GitURL returns the git address of repo, and makes no call.
func (f *fakeForge) GitURL(repo string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.urlCalls++

	switch {
	case f.urlErr != nil:
		return "", f.urlErr
	case f.fixed != "":
		return f.fixed, nil
	case !repoNamePattern.MatchString(repo):
		return "", fmt.Errorf("%w: the repository path must have the form owner/name", forge.ErrInvalid)
	case f.lower:
		repo = strings.ToLower(repo)
	default:
	}

	return f.base + "/" + repo + ".git", nil
}

// DropSharedToken records the name and the token.
func (f *fakeForge) DropSharedToken(repo string, t forge.Token) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.dropped = append(f.dropped, repo+" "+string(t.Value))

	if f.renewed != nil {
		f.token = *f.renewed
	}
}

// SharedRepoToken records the name and returns the token of the fake.
func (f *fakeForge) SharedRepoToken(_ context.Context, repo string) (forge.Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.asked = append(f.asked, repo)

	if f.tokenErr != nil {
		return forge.Token{Username: "", Value: nil, ExpiresAt: time.Time{}, Scoped: false, Kept: false}, f.tokenErr
	}

	return f.token, nil
}

// set changes the fake under its lock.
func (f *fakeForge) set(change func(f *fakeForge)) {
	f.mu.Lock()
	defer f.mu.Unlock()

	change(f)
}

// drops returns the calls of DropSharedToken.
func (f *fakeForge) drops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.dropped...)
}

// tokenNames returns the repository names that SharedRepoToken got.
func (f *fakeForge) tokenNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.asked...)
}

// fakeConnections opens the fake forge, or fails with err. F is the
// interface forge.Forge: the type parameter lets Open return the interface
// of the port.
type fakeConnections[F forge.Forge] struct {
	mu      sync.Mutex
	forge   F
	none    F
	err     error
	entries []audit.Entry
}

func (c *fakeConnections[F]) Open(_ context.Context, e audit.Entry, ns namespace.Name, id string) (F, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.entries = append(c.entries, e)

	switch {
	case c.err != nil:
		return c.none, c.err
	case ns != testNamespace || !strings.HasPrefix(id, "conn"):
		return c.none, fmt.Errorf("%w: %s", forge.ErrConnectionNotFound, id)
	default:
		return c.forge, nil
	}
}

// opens returns the number of calls of Open.
func (c *fakeConnections[F]) opens() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.entries)
}

// seen returns the entries that Open got.
func (c *fakeConnections[F]) seen() []audit.Entry {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]audit.Entry(nil), c.entries...)
}

// fakeNamespaces answers the namespace of a test, or fails with err. It
// fails for a context that ended, as a store does.
type fakeNamespaces struct {
	err atomic.Pointer[error]
}

func (n *fakeNamespaces) GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error) {
	none := namespace.Namespace{
		CreatedAt:           time.Time{},
		ID:                  "",
		Name:                "",
		PrimaryInstallation: "",
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
		FailoverVersion:     0,
	}

	if err := ctx.Err(); err != nil {
		return none, fmt.Errorf("get the namespace: %w", err)
	}

	if err := n.err.Load(); err != nil {
		return none, *err
	}

	found := none
	found.Name = name
	found.FailoverVersion = testFailover

	return found, nil
}

// appended is one call of Append.
type appended struct {
	fence namespace.Fence
	entry audit.Entry
}

// fakeAudit records each entry, or fails with err. It fails for a context
// that ended, as a store does.
type fakeAudit struct {
	mu    sync.Mutex
	err   error
	calls []appended
}

func (a *fakeAudit) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return e, fmt.Errorf("append the audit entry: %w", err)
	}

	if a.err != nil {
		return e, a.err
	}

	a.calls = append(a.calls, appended{fence: fence, entry: e})

	return e, nil
}

// entries returns the calls of Append that passed.
func (a *fakeAudit) entries() []appended {
	a.mu.Lock()
	defer a.mu.Unlock()

	return append([]appended(nil), a.calls...)
}

// syncBuffer is a buffer for the log of an adapter, which several
// goroutines can write.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	n, err := b.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("write the log: %w", err)
	}

	return n, nil
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// setup holds the configuration of the adapter of one test.
type setup struct {
	rules egress.Rules
	// answers are the addresses that the resolver gives for every name. Nil
	// means 127.0.0.1.
	answers []string
	// noAnswer makes the resolver answer no address for every name.
	noAnswer bool
	roots    *x509.CertPool
	timeout  time.Duration
	idle     time.Duration
	maxPack  int64
}

// local returns the setup of a test that reaches the servers of host on the
// loopback address.
func local(host *gitHost) setup {
	return setup{
		rules:    egress.Rules{Allow: nil, LoopbackForTests: true},
		answers:  nil,
		noAnswer: false,
		roots:    host.roots,
		timeout:  0,
		idle:     0,
		maxPack:  0,
	}
}

// strict returns the setup of a test with the rules of a server: the
// loopback address does not pass. The resolver answers answers.
func strict(answers ...string) setup {
	return setup{
		rules:    egress.Rules{Allow: nil, LoopbackForTests: false},
		answers:  answers,
		noAnswer: len(answers) == 0,
		roots:    nil,
		timeout:  0,
		idle:     0,
		maxPack:  0,
	}
}

// harness is one adapter with its fakes.
type harness struct {
	adapter    *gitfetch.Adapter
	forge      *fakeForge
	conns      *fakeConnections[forge.Forge]
	namespaces *fakeNamespaces
	audit      *fakeAudit
	logs       *syncBuffer
	lost       *atomic.Int64
	// hosts are the servers of the test. The check of the secrets reads
	// their requests.
	hosts []*gitHost
}

// newHarness makes the adapter of s. The fake forge has the git address of
// the first of hosts, and the check of the secrets reads all of them.
func newHarness(t *testing.T, s setup, hosts ...*gitHost) *harness {
	t.Helper()

	f := newFakeForge()
	if len(hosts) > 0 {
		f.base = hosts[0].base
	}

	h := &harness{
		adapter:    nil,
		forge:      f,
		conns:      &fakeConnections[forge.Forge]{mu: sync.Mutex{}, forge: f, none: nil, err: nil, entries: nil},
		namespaces: &fakeNamespaces{err: atomic.Pointer[error]{}},
		audit:      &fakeAudit{mu: sync.Mutex{}, err: nil, calls: nil},
		logs:       &syncBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}},
		lost:       new(atomic.Int64),
		hosts:      hosts,
	}

	adapter, err := gitfetch.New(h.config(t, s))
	if err != nil {
		t.Fatalf("New = %v", err)
	}

	t.Cleanup(adapter.CloseIdleConnections)

	h.adapter = adapter

	return h
}

// config returns the configuration of the adapter of s with the fakes of h.
func (h *harness) config(t *testing.T, s setup) gitfetch.Config {
	t.Helper()

	answers := s.answers
	if answers == nil && !s.noAnswer {
		answers = []string{loopback}
	}

	return gitfetch.Config{
		Connections: h.conns,
		Namespaces:  h.namespaces,
		Audit:       h.audit,
		Rules:       s.rules,
		TLS:         tlspolicy.Policy{},
		RootCAs:     s.roots,
		Resolver:    fakeResolver(t, answers),
		Timeout:     s.timeout,
		IdleTimeout: s.idle,
		MaxPack:     s.maxPack,
		Now:         testNow,
		AuditLost:   func() { h.lost.Add(1) },
		Logger: slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{
			AddSource: false, Level: slog.LevelDebug, ReplaceAttr: nil,
		})),
	}
}

// callerEntry returns the entry of the caller of a fetch: a job that a
// person started. Its action, kind and outcome are not those of a refusal,
// so a test sees that the adapter sets them.
func callerEntry() audit.Entry {
	return audit.Entry{
		At:            time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		Namespace:     "another-namespace",
		Subject:       "user:alice",
		IDPSubject:    "idp|alice",
		TokenID:       "tok-1",
		Action:        "job:start",
		Object:        "job/1",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       []audit.Change{{Key: "note", Old: nil, New: "started", Layer: "", TakesEffect: ""}},
		SourceIP:      "",
		UserAgent:     "test",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "req-1",
		ObjectID:      "job-1",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: audit.PrincipalKindPerson,
		JobID:         "job-1",
		Reason:        "the job needs the source",
		Origin:        nil,
	}
}

// request returns the request for commit of repository in the object format
// SHA-1.
func request(repository, commit string) source.Request {
	return source.Request{
		Namespace:  testNamespace,
		Connection: testConnection,
		Repository: repository,
		Commit:     commit,
		Format:     source.FormatSHA1,
		Filter: portsource.Filter{
			Submodules: nil, LargeFiles: nil, FailOnDenied: false, ProtectedBranches: nil,
		},
	}
}

// result is the result of one fetch, with the bytes that the writer got.
type result struct {
	size int64
	sum  string
	pack []byte
	err  error
}

// fetch runs one fetch of r for the caller of callerEntry.
func (h *harness) fetch(ctx context.Context, r source.Request) result {
	var pack bytes.Buffer

	size, sum, err := h.adapter.For(callerEntry()).Fetch(ctx, r, &pack)

	return result{size: size, sum: sum, pack: pack.Bytes(), err: err}
}

// fetched runs one fetch of r, and returns h with its result.
func (h *harness) fetched(ctx context.Context, r source.Request) (*harness, result) {
	res := h.fetch(ctx, r)

	return h, res
}

// secrets returns the texts that no error, log line or audit entry can
// hold: the token, and the value of the header Authorization.
func secrets() []string {
	basic := base64.StdEncoding.EncodeToString([]byte(testUser + ":" + fakeToken()))

	return []string{fakeToken(), basic}
}

// noSecret fails the test when the text of err, the log of the adapter or
// an audit entry holds the token, or when a server that is not the git
// address of the connection got the header Authorization.
func (h *harness) noSecret(t *testing.T, err error) {
	t.Helper()

	texts := map[string]string{"the log": h.logs.String()}

	if err != nil {
		texts["the error"] = err.Error()
		texts["the error with %+v"] = fmt.Sprintf("%+v", err)
		texts["the error with %#v"] = fmt.Sprintf("%#v", err)
	}

	for i, text := range h.auditTexts() {
		texts[fmt.Sprintf("the audit entry %d", i)] = text
	}

	for where, text := range texts {
		for _, secret := range secrets() {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds the token: %s", where, text)
			}
		}
	}

	for _, host := range h.hosts {
		host.checkAuthorization(t)
	}
}

// wantClass fails the test when the class of res is not want, and checks
// the secrets.
func (h *harness) wantClass(t *testing.T, res result, want string) {
	t.Helper()

	if got := classOf(res.err); got != want {
		t.Errorf("Fetch = %v: the class is %s, want %s", res.err, got, want)
	}

	if res.err != nil && (res.size != 0 || res.sum != "") {
		t.Errorf("Fetch = size %d, hash %q with the error %v, want no result", res.size, res.sum, res.err)
	}

	h.noSecret(t, res.err)
}

// auditTexts returns each audit entry of h as a text with every field, and
// each entry that the forge connections got.
func (h *harness) auditTexts() []string {
	calls, opened := h.audit.entries(), h.conns.seen()
	texts := make([]string, 0, len(calls)+len(opened))

	for i := range calls {
		texts = append(texts, fmt.Sprintf("%+v %+v", calls[i].entry, calls[i].fence))
	}

	for i := range opened {
		texts = append(texts, fmt.Sprintf("%+v", opened[i]))
	}

	return texts
}

// denials returns the reasons of the audit entries of h.
func (h *harness) denials() []string {
	calls := h.audit.entries()
	reasons := make([]string, 0, len(calls))

	for i := range calls {
		reasons = append(reasons, calls[i].entry.Reason)
	}

	return reasons
}

// wantDenials fails the test when the audit entries of h are not one entry
// for each class of classes, in this order.
func (h *harness) wantDenials(t *testing.T, classes ...string) {
	t.Helper()

	got := h.denials()
	if len(got) != len(classes) {
		t.Fatalf("the audit log holds the reasons %q, want the classes %q", got, classes)
	}

	for i, class := range classes {
		if !strings.HasSuffix(got[i], ": "+class) {
			t.Errorf("the reason of the audit entry %d is %q, want the class %q", i, got[i], class)
		}
	}

	if n := h.lost.Load(); n != 0 {
		t.Errorf("the adapter counted %d lost audit entries, want 0", n)
	}
}
