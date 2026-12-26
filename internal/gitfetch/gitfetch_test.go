package gitfetch_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/gitfetch"
	"opendustpan.org/opendustpan/internal/gitwire"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/forge"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// TestFetchFromGitHost fetches one commit from git http-backend behind a TLS
// server, through the HTTP client with the outbound address rules, with a
// fake forge connection. The Git host answers only a request with the token
// of the connection. The repository is given as its path and as each form
// of its git address.
func TestFetchFromGitHost(t *testing.T) {
	t.Parallel()

	spellings := []struct {
		name       string
		repository func(host *gitHost) string
	}{
		{"the path of the repository", func(*gitHost) string { return testRepository }},
		{"the git address", func(host *gitHost) string { return host.base + "/acme/infra.git" }},
		{"the git address with no .git", func(host *gitHost) string { return host.base + "/acme/infra" }},
		{"the git address with a slash at its end", func(host *gitHost) string {
			return host.base + "/acme/infra.git/"
		}},
		{"the git address with no .git and a slash", func(host *gitHost) string {
			return host.base + "/acme/infra/"
		}},
		{"the host in capital letters", func(host *gitHost) string {
			return "https://" + strings.ToUpper(host.host) + "/acme/infra.git"
		}},
		{"the scheme in capital letters", func(host *gitHost) string {
			return "HTTPS://" + host.host + "/acme/infra.git"
		}},
	}

	for _, format := range []source.ObjectFormat{source.FormatSHA1, source.FormatSHA256} {
		t.Run(string(format), func(t *testing.T) {
			t.Parallel()

			r := newRepo(t, format)

			for _, tt := range spellings {
				t.Run(tt.name, func(t *testing.T) {
					t.Parallel()

					host := serve(t, "example.com", needsToken(r)).givesToken()
					h := newHarness(t, local(host), host)

					res := h.fetch(t.Context(), r.request(tt.repository(host), r.head))
					h.wantClass(t, res, classOK)
					wantTokenOnEachRequest(t, h, host)
					wantPack(t, r, res)
				})
			}
		})
	}
}

// wantTokenOnEachRequest checks that the fetch asked the forge for one token
// for the repository of the test, and that the two requests of the fetch
// carried it.
func wantTokenOnEachRequest(t *testing.T, h *harness, host *gitHost) {
	t.Helper()

	if names := h.forge.tokenNames(); !slices.Equal(names, []string{testRepository}) {
		t.Errorf("SharedRepoToken got the names %q, want one call for %q", names, testRepository)
	}

	reqs := host.requests()
	if len(reqs) != 2 || reqs[0].method != http.MethodGet || reqs[1].method != http.MethodPost {
		t.Fatalf("the Git host got the requests %+v, want one GET and one POST", reqs)
	}

	for _, r := range reqs {
		if want := "Basic " + secrets()[1]; r.authorization != want {
			t.Errorf("%s %s carried the header Authorization %q, want the token", r.method, r.path, r.authorization)
		}
	}

	if n := h.conns.opens(); n != 1 {
		t.Errorf("the fetch opened the connection %d times, want 1", n)
	}

	h.wantDenials(t)
}

// wantPack checks that the writer got the bytes that the result names, and
// that git takes them as the pack of the head commit.
func wantPack(t *testing.T, r *repo, res result) {
	t.Helper()

	if res.err != nil {
		t.Fatalf("Fetch = %v", res.err)
	}

	sum := sha256.Sum256(res.pack)
	if res.size != int64(len(res.pack)) || res.sum != hex.EncodeToString(sum[:]) {
		t.Fatalf("Fetch = size %d hash %s; the writer got %d bytes with the hash %x", res.size, res.sum,
			len(res.pack), sum)
	}

	r.checkPack(t, res.pack, r.head)
}

// TestPackReadersFail checks that the methods that read a pack fail the
// fetch for good: the adapter has no reader of the pack format.
func TestPackReadersFail(t *testing.T) {
	t.Parallel()

	h := newHarness(t, strict(loopback))
	f := h.adapter.For(callerEntry())
	r := request(testRepository, scriptedCommit())
	pack := bytes.NewReader(nil)

	calls := map[string]func() (int, error){
		"Submodules": func() (int, error) {
			subs, err := f.Submodules(t.Context(), r, pack, 0)

			return len(subs), err
		},
		"LargeFiles": func() (int, error) {
			files, err := f.LargeFiles(t.Context(), r, pack, 0)

			return len(files), err
		},
		"LargeFile": func() (int, error) {
			return 0, f.LargeFile(t.Context(), r, strings.Repeat("a", 64), 1, io.Discard)
		},
	}

	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			n, err := call()
			if n != 0 || classOf(err) != classFailed {
				t.Fatalf("%s = %d values, %v; want none and source.ErrFetchFailed", name, n, err)
			}
		})
	}
}

// portCase is one error of the client or of the Forge port, with the error
// of the port source.Fetcher that the adapter must give for it.
type portCase struct {
	name string
	// host is the Git host. Nil is a host that serves the smallest pack.
	host http.Handler
	// arrange changes the fakes before the fetch.
	arrange func(h *harness)
	// change changes the request before the fetch.
	change  func(r *source.Request)
	maxPack int64
	want    string
	// is lists the errors that the error of the fetch must match.
	is []error
	// status is the HTTP status that the error must hold, or 0.
	status int
	// requests is the number of requests that the Git host must get, and
	// opens the number of calls that the forge connections must get.
	requests int
	opens    int
}

// statusCases returns one row for each HTTP status of the Git host.
func statusCases() []portCase {
	statuses := map[int]string{
		http.StatusUnauthorized:        classFailed,
		http.StatusForbidden:           classFailed,
		http.StatusNotFound:            classFailed,
		http.StatusBadRequest:          classRetry,
		http.StatusRequestTimeout:      classRetry,
		http.StatusTooManyRequests:     classRetry,
		http.StatusInternalServerError: classRetry,
		http.StatusBadGateway:          classRetry,
		http.StatusServiceUnavailable:  classRetry,
		http.StatusNoContent:           classRetry,
	}
	cases := make([]portCase, 0, 2*len(statuses))

	for status, want := range statuses {
		text := http.StatusText(status)

		cases = append(cases, portCase{
			name: "the first request gets the status " + text,
			host: goodScript().withAdvert(status, "text/plain", text), arrange: nil, change: nil, maxPack: 0,
			want: want, is: nil, status: status, requests: 1, opens: 1,
		}, portCase{
			name: "the second request gets the status " + text,
			host: goodScript().withAnswer(status, "text/plain", text), arrange: nil, change: nil, maxPack: 0,
			want: want, is: nil, status: status, requests: 2, opens: 1,
		})
	}

	return cases
}

// protocolCases returns one row for each error of the git client that a
// scripted Git host can cause.
func protocolCases() []portCase {
	good := goodScript()
	pack := packAnswer(smallPack())

	row := func(name string, host http.Handler, want string, requests int, is ...error) portCase {
		return portCase{
			name: name, host: host, arrange: nil, change: nil, maxPack: 0, want: want, is: is, status: 0,
			requests: requests, opens: 1,
		}
	}

	limit := func(name string, maxPack int64, want string, is ...error) portCase {
		c := row(name, nil, want, 2, is...)
		c.maxPack = maxPack

		return c
	}

	return []portCase{
		row("a fetch with no error", nil, classOK, 2),
		limit("a pack of the size of the limit", minPack, classOK),
		limit("a pack one byte above the limit", minPack-1, classTooLarge, gitwire.ErrTooLarge),
		row("the Git host refuses with an error line", good.withAnswer(http.StatusOK, typeResult,
			pkt("ERR upload-pack: not our ref\n")), classFailed, 2, gitwire.ErrRemote),
		row("the Git host refuses on the error stream", good.withAnswer(http.StatusOK, typeResult,
			pkt("packfile\n")+pkt("\x03fatal: no\n")+flush), classFailed, 2, gitwire.ErrRemote),
		row("the Git host answers in protocol version 0", good.withAdvert(http.StatusOK, typeAdvert,
			pkt("# service=git-upload-pack\n")+flush+pkt(scriptedCommit()+" HEAD\x00shallow\n")+flush),
			classFailed, 1, gitwire.ErrUnsupported),
		row("the Git host answers with the dumb protocol", good.withAdvert(http.StatusOK, "text/plain",
			scriptedCommit()+"\trefs/heads/main\n"), classFailed, 1, gitwire.ErrUnsupported),
		row("the Git host has no shallow fetch", good.withAdvert(http.StatusOK, typeAdvert,
			pkt("version 2\n")+pkt("fetch\n")+flush), classFailed, 1, gitwire.ErrUnsupported),
		row("the repository has another object format", good.withAdvert(http.StatusOK, typeAdvert,
			pkt("version 2\n")+pkt("fetch=shallow\n")+pkt("object-format=sha256\n")+flush),
			classFailed, 1, gitwire.ErrUnsupported),
		row("the pack answer has another content type", good.withAnswer(http.StatusOK, "text/html", pack),
			classFailed, 2, gitwire.ErrUnsupported),
		row("the advertisement ends early", good.withAdvert(http.StatusOK, typeAdvert, pkt("version 2\n")),
			classRetry, 1, io.ErrUnexpectedEOF),
		row("the pack ends early", good.withAnswer(http.StatusOK, typeResult, pack[:len(pack)-10]),
			classRetry, 2, io.ErrUnexpectedEOF),
		row("the pack answer is empty", good.withAnswer(http.StatusOK, typeResult, ""),
			classRetry, 2, io.ErrUnexpectedEOF),
		row("a pkt-line has a length that is not valid", good.withAnswer(http.StatusOK, typeResult, "zzzz"),
			classRetry, 2, gitwire.ErrProtocol),
		row("the answer is not a pack", good.withAnswer(http.StatusOK, typeResult,
			packAnswer(strings.Repeat("x", minPack))), classRetry, 2, gitwire.ErrProtocol),
		row("the Git host answers a redirect", script{
			advert: canned{status: http.StatusFound, contentType: "", body: "", location: "/other"},
			answer: good.answer,
		}, classFailed, 1, gitwire.ErrRedirect),
	}
}

// forgeCases returns one row for each error of the forge connections and of
// the Forge port. No row sends a request to the Git host.
func forgeCases() []portCase {
	row := func(name string, arrange func(h *harness), want string, is ...error) portCase {
		return portCase{
			name: name, host: nil, arrange: arrange, change: nil, maxPack: 0, want: want, is: is, status: 0,
			requests: 0, opens: 1,
		}
	}

	open := func(err error) func(h *harness) {
		return func(h *harness) { h.conns.err = err }
	}

	token := func(err error) func(h *harness) {
		return func(h *harness) { h.forge.set(func(f *fakeForge) { f.tokenErr = err }) }
	}

	gitURL := func(address string, err error) func(h *harness) {
		return func(h *harness) { h.forge.set(func(f *fakeForge) { f.fixed, f.urlErr = address, err }) }
	}

	credential := func(user, value string) func(h *harness) {
		return func(h *harness) {
			h.forge.set(func(f *fakeForge) { f.token.Username, f.token.Value = user, []byte(value) })
		}
	}

	return []portCase{
		row("no connection with the ID", open(forge.ErrConnectionNotFound), classFailed,
			forge.ErrConnectionNotFound),
		row("the forge refuses the credential of the connection", open(forge.ErrAuth), classFailed, forge.ErrAuth),
		row("the key of the connection does not open", open(fmt.Errorf("%w: %w: connect to %s", forge.ErrAuth,
			forge.ErrKeyNotOpened, privateAddress)), classFailed, forge.ErrKeyNotOpened),
		row("the address of the forge is refused", token(fmt.Errorf("%w: %w: %s", forge.ErrAuth,
			forge.ErrAddressRefused, privateAddress)), classFailed, forge.ErrAddressRefused),
		row("the forge does not answer for the connection", open(forge.ErrUnavailable), classRetry,
			forge.ErrUnavailable),
		row("the credential of the connection is not available now", open(fmt.Errorf("%w: %w", forge.ErrAuth,
			forge.ErrUnavailable)), classRetry, forge.ErrUnavailable),
		row("a refused address of a forge that does not answer", open(fmt.Errorf("%w: %w: %w", forge.ErrAuth,
			forge.ErrUnavailable, forge.ErrAddressRefused)), classFailed, forge.ErrAddressRefused),
		row("an unknown error of the connections", open(io.ErrClosedPipe), classRetry, io.ErrClosedPipe),
		row("the forge has no such repository", token(forge.ErrNotFound), classFailed, forge.ErrNotFound),
		row("the forge refuses the credential for the token", token(forge.ErrAuth), classFailed, forge.ErrAuth),
		row("the forge has no token for git", token(forge.ErrUnsupported), classFailed, forge.ErrUnsupported),
		row("the forge refuses the repository name for the token", token(forge.ErrInvalid), classFailed,
			forge.ErrInvalid),
		row("the forge refuses the token", token(forge.ErrRefused), classFailed, forge.ErrRefused),
		row("the forge does not answer for the token", token(forge.Unavailable(time.Minute, "rate limit")),
			classRetry, forge.ErrUnavailable),
		row("an unknown error of the token", token(io.ErrClosedPipe), classRetry, io.ErrClosedPipe),
		row("the forge refuses the repository name", gitURL("", forge.ErrInvalid), classFailed, forge.ErrInvalid),
		row("the git address has no host", gitURL("/acme/infra.git", nil), classFailed),
		row("the git address does not parse", gitURL("https://exa mple.com/acme/infra.git", nil), classFailed),
		row("the git address is not https", gitURL("http://example.com/acme/infra.git", nil), classFailed),
		row("the git address has a query", gitURL("https://example.com/acme/infra.git?a=b", nil), classFailed),
		row("the token has a line feed", credential(testUser, fakeToken()+"\n"), classFailed),
		row("the token has a carriage return and a header", credential(testUser, fakeToken()+"\r\nX-A: b"),
			classFailed),
		row("the token is empty", credential(testUser, ""), classFailed),
		row("the user name of the token is empty", credential("", fakeToken()), classFailed),
		row("the user name of the token has a colon", credential("a:b", fakeToken()), classFailed),
		row("the user name of the token has a line feed", credential("a\nb", fakeToken()), classFailed),
	}
}

// invalidCases returns one row for each request that fails Validate. No row
// opens the forge connection.
func invalidCases() []portCase {
	row := func(name string, change func(r *source.Request)) portCase {
		return portCase{
			name: name, host: nil, arrange: nil, change: change, maxPack: 0, want: classInvalid, is: nil,
			status: 0, requests: 0, opens: 0,
		}
	}

	return []portCase{
		row("no namespace", func(r *source.Request) { r.Namespace = "" }),
		row("no connection", func(r *source.Request) { r.Connection = "" }),
		row("no repository", func(r *source.Request) { r.Repository = "" }),
		row("no commit", func(r *source.Request) { r.Commit = "" }),
		row("a short commit", func(r *source.Request) { r.Commit = "abc123" }),
		row("a commit in capital letters", func(r *source.Request) { r.Commit = strings.Repeat("A", 40) }),
		row("a commit with a line feed", func(r *source.Request) { r.Commit = strings.Repeat("a", 39) + "\n" }),
		row("a branch name as the commit", func(r *source.Request) { r.Commit = "refs/heads/main" }),
		row("a SHA-1 commit with the format SHA-256", func(r *source.Request) { r.Format = source.FormatSHA256 }),
		row("a SHA-256 commit with the format SHA-1", func(r *source.Request) {
			r.Commit = strings.Repeat("a", 64)
		}),
		row("no object format", func(r *source.Request) { r.Format = "" }),
		row("an unknown object format", func(r *source.Request) { r.Format = "md5" }),
		row("a filter that is not valid", func(r *source.Request) {
			r.Filter.Submodules = []portsource.URLPattern{""}
		}),
	}
}

// TestErrorsOfThePort checks the error of the port source.Fetcher for each
// error of the git client, of the forge connections and of the Forge port:
// source.ErrFetchFailed for an error that a new try cannot repair,
// source.ErrTooLarge for a pack above the limit, portsource.ErrInvalid for a
// request that is not valid, and none of them for an error that can pass.
func TestErrorsOfThePort(t *testing.T) {
	t.Parallel()

	cases := slices.Concat(statusCases(), protocolCases(), forgeCases(), invalidCases())

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			runPortCase(t, &tt)
		})
	}
}

func runPortCase(t *testing.T, tt *portCase) {
	t.Helper()

	handler := tt.host
	if handler == nil {
		handler = goodScript()
	}

	host := serve(t, "example.com", handler).givesToken()
	s := local(host)
	s.maxPack = tt.maxPack
	h := newHarness(t, s, host)

	if tt.arrange != nil {
		tt.arrange(h)
	}

	r := request(testRepository, scriptedCommit())
	if tt.change != nil {
		tt.change(&r)
	}

	res := h.fetch(t.Context(), r)
	h.wantClass(t, res, tt.want)
	wantErrors(t, res.err, tt.is, tt.status)

	// The next fetch gets a new token only after the Git host refused this one.
	var drops []string
	if tt.status == http.StatusUnauthorized || tt.status == http.StatusForbidden {
		drops = []string{testRepository + " " + fakeToken()}
	}

	if got := h.forge.drops(); !slices.Equal(got, drops) {
		t.Errorf("the fetch dropped %d tokens, want %d", len(got), len(drops))
	}

	if tt.want == classFailed {
		wantText(t, res.err)
	}

	if n := len(host.requests()); n != tt.requests {
		t.Errorf("the Git host got %d requests, want %d", n, tt.requests)
	}

	if n := h.conns.opens(); n != tt.opens {
		t.Errorf("the fetch opened the connection %d times, want %d", n, tt.opens)
	}

	if tt.maxPack != 0 && int64(len(res.pack)) > tt.maxPack {
		t.Errorf("the writer got %d bytes, more than the limit of %d", len(res.pack), tt.maxPack)
	}
}

// privateAddress is an address that no text for a job has.
const privateAddress = "10.2.3.4"

// wantText fails the test when err has no text for the job, or a text with an address.
func wantText(t *testing.T, err error) {
	t.Helper()

	var failed *source.FailedError
	if !errors.As(err, &failed) {
		t.Fatalf("Fetch = %v, want a FailedError", err)
	}

	text := failed.Text()
	if text == "" {
		t.Error("the text for the job is empty")
	}

	for _, part := range []string{privateAddress, "example.com", "://", ".git/"} {
		if strings.Contains(text, part) {
			t.Errorf("the text for the job = %q, want one with no address", text)
		}
	}
}

// TestFailedText checks that the text for the job names the cause that a person can
// repair, and the message of the Git host.
func TestFailedText(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		host http.Handler
		open error
		want string
	}{
		{
			"a key that does not open", nil, fmt.Errorf("%w: %w", forge.ErrAuth, forge.ErrKeyNotOpened),
			forge.ErrKeyNotOpened.Error(),
		},
		{
			"no registration", nil, fmt.Errorf("%w: %w", forge.ErrAuth, forge.ErrNoRegistration),
			forge.ErrNoRegistration.Error(),
		},
		{"an installation of another namespace", nil, fmt.Errorf("%w: %w", forge.ErrAuth,
			forge.ErrInstallationNotAssigned), forge.ErrInstallationNotAssigned.Error()},
		{
			"a refused address", nil, fmt.Errorf("%w: %w", forge.ErrAuth, forge.ErrAddressRefused),
			forge.ErrAddressRefused.Error(),
		},
		{"a message of the Git host", goodScript().withAnswer(http.StatusOK, typeResult,
			pkt("ERR the repository is archived\n")), nil, ": the repository is archived"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var handler http.Handler = goodScript()
			if tt.host != nil {
				handler = tt.host
			}

			host := serve(t, "example.com", handler).givesToken()
			h := newHarness(t, local(host), host)
			h.conns.err = tt.open

			res := h.fetch(t.Context(), request(testRepository, scriptedCommit()))

			var failed *source.FailedError
			if !errors.As(res.err, &failed) || !strings.HasSuffix(failed.Text(), tt.want) {
				t.Errorf("Fetch = %v, want a text for the job that ends with %q", res.err, tt.want)
			}
		})
	}
}

// wantErrors fails the test when err does not match each error of is, or
// does not hold the HTTP status status.
func wantErrors(t *testing.T, err error, is []error, status int) {
	t.Helper()

	for _, want := range is {
		if !errors.Is(err, want) {
			t.Errorf("Fetch = %v, want an error that is %q", err, want)
		}
	}

	var got *gitwire.StatusError
	if status != 0 && (!errors.As(err, &got) || got.Code != status) {
		t.Errorf("Fetch = %v, want an error with the HTTP status %d", err, status)
	}
}

// TestErrorsOfThePortFromGit checks the errors of the port against git
// http-backend: a commit and a repository that the Git host does not have,
// a repository of another object format, and a pack above the limit.
func TestErrorsOfThePortFromGit(t *testing.T) {
	t.Parallel()

	sha1Repo, sha256Repo := newRepo(t, source.FormatSHA1), newRepo(t, source.FormatSHA256)
	repoOf := func(f source.ObjectFormat) *repo {
		if f == source.FormatSHA256 {
			return sha256Repo
		}

		return sha1Repo
	}

	tests := []struct {
		name       string
		serves     source.ObjectFormat
		repository string
		commit     string
		asks       source.ObjectFormat
		maxPack    int64
		want       string
		is         []error
		status     int
	}{
		{
			"a commit that the repository does not have", source.FormatSHA1, testRepository,
			strings.Repeat("1", 40), source.FormatSHA1, 0, classFailed,
			[]error{gitwire.ErrRemote},
			0,
		},
		{
			"a SHA-256 commit that the repository does not have", source.FormatSHA256, testRepository,
			strings.Repeat("1", 64), source.FormatSHA256, 0, classFailed,
			[]error{gitwire.ErrRemote},
			0,
		},
		{
			"a repository that the Git host does not have", source.FormatSHA1, "acme/none",
			sha1Repo.head, source.FormatSHA1, 0, classFailed, nil, http.StatusNotFound,
		},
		{
			"a SHA-256 commit for a SHA-1 repository", source.FormatSHA1, testRepository,
			strings.Repeat("1", 64), source.FormatSHA256, 0, classFailed,
			[]error{gitwire.ErrUnsupported},
			0,
		},
		{
			"a SHA-1 commit for a SHA-256 repository", source.FormatSHA256, testRepository,
			sha1Repo.head, source.FormatSHA1, 0, classFailed,
			[]error{gitwire.ErrUnsupported},
			0,
		},
		{
			"a pack above the limit", source.FormatSHA1, testRepository, sha1Repo.head,
			source.FormatSHA1, 1024, classTooLarge,
			[]error{gitwire.ErrTooLarge},
			0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			host := serve(t, "example.com", needsToken(repoOf(tt.serves))).givesToken()
			s := local(host)
			s.maxPack = tt.maxPack
			h := newHarness(t, s, host)

			r := request(tt.repository, tt.commit)
			r.Format = tt.asks

			res := h.fetch(t.Context(), r)
			h.wantClass(t, res, tt.want)
			wantErrors(t, res.err, tt.is, tt.status)
		})
	}
}

// TestNewChecksTheConfiguration checks that New refuses a configuration with
// a dependency that is nil or a limit that is negative, and takes the zero
// value of each limit.
func TestNewChecksTheConfiguration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(cfg *gitfetch.Config)
		valid  bool
	}{
		{"the configuration of a test", func(*gitfetch.Config) {}, true},
		{"no limit, no clock, no counter and no logger", func(cfg *gitfetch.Config) {
			cfg.Timeout, cfg.IdleTimeout, cfg.MaxPack = 0, 0, 0
			cfg.Now, cfg.AuditLost, cfg.Logger, cfg.Resolver, cfg.RootCAs = nil, nil, nil, nil, nil
		}, true},
		{"no connections", func(cfg *gitfetch.Config) { cfg.Connections = nil }, false},
		{"no namespaces", func(cfg *gitfetch.Config) { cfg.Namespaces = nil }, false},
		{"no audit log", func(cfg *gitfetch.Config) { cfg.Audit = nil }, false},
		{"a negative time limit", func(cfg *gitfetch.Config) { cfg.Timeout = -1 }, false},
		{"a negative idle time", func(cfg *gitfetch.Config) { cfg.IdleTimeout = -1 }, false},
		{"a negative byte limit", func(cfg *gitfetch.Config) { cfg.MaxPack = -1 }, false},
		{"the byte limit of the source", func(cfg *gitfetch.Config) { cfg.MaxPack = source.MaxPack }, true},
		{
			"a byte limit above the limit of the source",
			func(cfg *gitfetch.Config) { cfg.MaxPack = source.MaxPack + 1 },
			false,
		},
		{"the largest byte limit", func(cfg *gitfetch.Config) { cfg.MaxPack = math.MaxInt64 }, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, strict(loopback))
			cfg := h.config(t, strict(loopback))
			tt.change(&cfg)

			adapter, err := gitfetch.New(cfg)
			if adapter != nil {
				t.Cleanup(adapter.CloseIdleConnections)
			}

			if valid := err == nil && adapter != nil; valid != tt.valid {
				t.Fatalf("New = %v, %v; want valid %t", adapter, err, tt.valid)
			}

			if !tt.valid && (!errors.Is(err, portsource.ErrInvalid) || adapter != nil) {
				t.Fatalf("New = %v, %v; want no adapter and portsource.ErrInvalid", adapter, err)
			}
		})
	}
}

// TestNoTokenForAGitAddressWithNoHost checks that the fetch asks the forge
// for no token, and sends no request, when the git address that the forge
// gives has no host: a token needs the host that it is for.
func TestNoTokenForAGitAddressWithNoHost(t *testing.T) {
	t.Parallel()

	for _, address := range []string{"/acme/infra.git", "acme/infra.git", "https:///acme/infra.git", "https://exa mple.com/a"} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()

			host := serve(t, "example.com", goodScript()).givesToken()
			h := newHarness(t, local(host), host)
			h.forge.set(func(f *fakeForge) { f.fixed = address })

			res := h.fetch(t.Context(), request(testRepository, scriptedCommit()))
			h.noSecret(t, res.err)

			if names := h.forge.tokenNames(); res.err == nil || len(names) != 0 || len(host.requests()) != 0 {
				t.Fatalf("Fetch = %v with the token requests %q and %d requests to the Git host; want an error, "+
					"no token and no request", res.err, names, len(host.requests()))
			}

			if !errors.Is(res.err, source.ErrFetchFailed) {
				t.Errorf("Fetch = %v, want source.ErrFetchFailed", res.err)
			}
		})
	}
}

// TestTokenThatIsNotValidIsRefusedByTheAdapter checks that the adapter
// itself refuses a token that the git protocol cannot carry, with the error
// of a credential that the forge refuses, and sends no request. The git
// client refuses such a credential too: this test fails when the adapter
// leaves the refusal to the client.
func TestTokenThatIsNotValidIsRefusedByTheAdapter(t *testing.T) {
	t.Parallel()

	token := func(user, value string) forge.Token {
		return forge.Token{Username: user, Value: []byte(value), ExpiresAt: time.Time{}, Scoped: false, Kept: false}
	}
	tests := map[string]forge.Token{
		"a token with a line feed":     token(testUser, fakeToken()+"\n"),
		"an empty token":               token(testUser, ""),
		"an empty user name":           token("", fakeToken()),
		"a user name with a colon":     token("a:b", fakeToken()),
		"a user name with a line feed": token("a\nb", fakeToken()),
	}

	for name, token := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			host := serve(t, "example.com", goodScript()).givesToken()
			h := newHarness(t, local(host), host)
			h.forge.set(func(f *fakeForge) { f.token = token })

			res := h.fetch(t.Context(), request(testRepository, scriptedCommit()))
			h.noSecret(t, res.err)

			if !errors.Is(res.err, source.ErrFetchFailed) || errors.Is(res.err, gitwire.ErrInvalid) {
				t.Errorf("Fetch = %v, want source.ErrFetchFailed from the adapter", res.err)
			}

			if n := len(host.requests()); n != 0 {
				t.Errorf("the Git host got %d requests, want 0", n)
			}
		})
	}
}

// TestARefusalOfAnotherHostDropsNoToken fetches an address that is not of the
// connection. That fetch sends no token, so its 401 says nothing about one.
func TestARefusalOfAnotherHostDropsNoToken(t *testing.T) {
	t.Parallel()

	host := serve(t, "example.com", goodScript())
	other := serve(t, "other.example.com", goodScript().withAdvert(http.StatusUnauthorized, "text/plain", "no"))
	h := newHarness(t, local(host), host, other)

	res := h.fetch(t.Context(), request(other.base+"/acme/infra.git", scriptedCommit()))
	wantErrors(t, res.err, nil, http.StatusUnauthorized)

	if got := h.forge.drops(); len(got) != 0 {
		t.Errorf("the fetch dropped %d tokens, want none", len(got))
	}
}

// TestARefusedKeptTokenGetsOneMoreTry fetches with a token that the Git host
// refuses. Only a token that the connection kept from before gives a second
// try, and no token gives a third.
func TestARefusedKeptTokenGetsOneMoreTry(t *testing.T) {
	t.Parallel()

	const (
		revoked = "revoked"
		second  = "second"
	)

	token := func(value string, kept bool) forge.Token {
		return forge.Token{
			Username: testUser, Value: []byte(value), ExpiresAt: time.Time{}, Scoped: false, Kept: kept,
		}
	}

	refusal := func(status int) http.Handler { return goodScript().withAdvert(status, "text/plain", "no") }

	tests := map[string]struct {
		host http.Handler
		// first is the token of the connection, and next the one after a drop.
		first, next forge.Token
		class       string
		// dropped are the refused tokens, and requests the requests that the
		// Git host got.
		dropped  []string
		requests int
	}{
		"a revoked kept token, then success": {
			needsToken(goodScript()), token(revoked, true), token(fakeToken(), false), classOK, []string{revoked}, 3,
		},
		"two refusals with 401": {
			refusal(http.StatusUnauthorized), token(revoked, true), token(second, false), classFailed,
			[]string{revoked, second},
			2,
		},
		"two refusals with 403": {
			refusal(http.StatusForbidden), token(revoked, true), token(second, false), classFailed,
			[]string{revoked, second},
			2,
		},
		"two refusals, and the second token is a kept one too": {
			refusal(http.StatusUnauthorized), token(revoked, true), token(second, true), classFailed,
			[]string{revoked, second},
			2,
		},
		"two refusals of the second request of a try": {
			goodScript().withAnswer(http.StatusForbidden, "text/plain", "no"), token(revoked, true),
			token(second, false), classFailed,
			[]string{revoked, second},
			4,
		},
		"a new token": {
			refusal(http.StatusUnauthorized), token(revoked, false), token(fakeToken(), false), classFailed,
			[]string{revoked},
			1,
		},
		"a kept token and a missing repository": {
			refusal(http.StatusNotFound), token(revoked, true), token(fakeToken(), false), classFailed, nil, 1,
		},
		"a kept token and a host that is not available": {
			refusal(http.StatusServiceUnavailable), token(revoked, true), token(fakeToken(), false), classRetry, nil, 1,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			host := serve(t, "example.com", tt.host).givesToken()
			h := newHarness(t, local(host), host)
			h.forge.set(func(f *fakeForge) { f.token, f.renewed = tt.first, &tt.next })

			res := h.fetch(t.Context(), request(testRepository, scriptedCommit()))
			h.wantClass(t, res, tt.class)

			if tt.class == classOK && string(res.pack) != smallPack() {
				t.Errorf("the writer got %d bytes, want the pack once", len(res.pack))
			}

			want := make([]string, 0, len(tt.dropped))
			for _, value := range tt.dropped {
				want = append(want, testRepository+" "+value)
			}

			if got := h.forge.drops(); !slices.Equal(got, want) {
				t.Errorf("the fetch dropped %q, want %q", got, want)
			}

			if n := len(host.requests()); n != tt.requests {
				t.Errorf("the Git host got %d requests, want %d", n, tt.requests)
			}
		})
	}
}

// TestNoErrorHoldsTheTokenOfTheFirstTry gives the refused token back in the
// error text of the second try.
func TestNoErrorHoldsTheTokenOfTheFirstTry(t *testing.T) {
	t.Parallel()

	const revoked = "revoked-token"

	echo := goodScript().withAnswer(http.StatusOK, typeResult, pkt("ERR "+revoked)+flush)
	host := serve(t, "example.com", needsToken(echo)).givesToken()
	h := newHarness(t, local(host), host)
	h.forge.set(func(f *fakeForge) {
		next := f.token
		f.renewed = &next
		f.token.Value, f.token.Kept = []byte(revoked), true
	})

	res := h.fetch(t.Context(), request(testRepository, scriptedCommit()))
	wantErrors(t, res.err, []error{gitwire.ErrRemote}, 0)

	if n := len(host.requests()); n != 3 {
		t.Errorf("the Git host got %d requests, want 3", n)
	}

	if strings.Contains(fmt.Sprint(res.err), revoked) {
		t.Error("the error holds the refused token")
	}
}
