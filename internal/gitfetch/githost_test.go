package gitfetch_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/source"
)

const (
	dnsTypeA    = 1
	dnsTypeAAAA = 28
	dnsHeader   = 12
)

// fakeResolver starts a DNS server on loopback that answers every name with
// the addresses in answers, and returns a resolver that asks only that
// server.
func fakeResolver(t *testing.T, answers []string) *net.Resolver {
	t.Helper()

	addrs := make([]netip.Addr, len(answers))
	for i, a := range answers {
		addrs[i] = netip.MustParseAddr(a)
	}

	var lc net.ListenConfig

	pc, err := lc.ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		serveDNS(pc, addrs)
	}()

	t.Cleanup(func() {
		if cerr := pc.Close(); cerr != nil {
			t.Error(cerr)
		}

		<-done
	})

	server := pc.LocalAddr().String()

	return &net.Resolver{
		PreferGo:     true,
		StrictErrors: false,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer

			return d.DialContext(ctx, "udp", server)
		},
	}
}

// serveDNS answers each query with the addresses of the asked record type.
func serveDNS(pc net.PacketConn, answers []netip.Addr) {
	buf := make([]byte, 512)

	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}

		resp := dnsAnswer(buf[:n], answers)
		if resp == nil {
			continue
		}

		if _, err = pc.WriteTo(resp, from); err != nil {
			return
		}
	}
}

// dnsAnswer builds the response to one query, or nil when the query is not
// well formed.
func dnsAnswer(q []byte, answers []netip.Addr) []byte {
	if len(q) < dnsHeader+5 {
		return nil
	}

	end := dnsHeader

	for end < len(q) && q[end] != 0 {
		end += int(q[end]) + 1
	}

	end += 5 // the root label, the type and the class
	if end > len(q) {
		return nil
	}

	qtype := binary.BigEndian.Uint16(q[end-4:])

	type record struct {
		data []byte
		size uint16
	}

	var (
		records []record
		count   uint16
	)

	for _, a := range answers {
		switch {
		case qtype == dnsTypeA && a.Is4():
			b := a.As4()
			records = append(records, record{b[:], net.IPv4len})
			count++
		case qtype == dnsTypeAAAA && a.Is6():
			b := a.As16()
			records = append(records, record{b[:], net.IPv6len})
			count++
		default:
			continue
		}
	}

	resp := append([]byte{}, q[:end]...)
	resp[2], resp[3] = 0x81, 0x80 // a response, recursion available, no error
	binary.BigEndian.PutUint16(resp[6:], count)
	resp[8], resp[9], resp[10], resp[11] = 0, 0, 0, 0

	for _, r := range records {
		resp = append(resp, 0xC0, dnsHeader) // a pointer to the name of the question
		resp = binary.BigEndian.AppendUint16(resp, qtype)
		resp = binary.BigEndian.AppendUint16(resp, 1) // class IN
		resp = binary.BigEndian.AppendUint32(resp, 0) // time to live
		resp = binary.BigEndian.AppendUint16(resp, r.size)
		resp = append(resp, r.data...)
	}

	return resp
}

// hasIPv6 reports whether the machine can open the IPv6 sockets that the
// answers need. The dial guard runs after the socket opens, so a machine
// with no IPv6 fails earlier, with another error.
func hasIPv6(t *testing.T, answers []string) bool {
	t.Helper()

	for _, s := range answers {
		if a := netip.MustParseAddr(s); !a.Is6() || a.Is4In6() {
			continue
		}

		var lc net.ListenConfig

		pc, err := lc.ListenPacket(t.Context(), "udp6", "[::1]:0")
		if err != nil {
			return false
		}

		if cerr := pc.Close(); cerr != nil {
			t.Error(cerr)
		}

		return true
	}

	return true
}

// countingListener listens on loopback and counts the connections that it
// accepts. It closes each one with no answer. A fetch that passes the dial
// guard connects to it.
func countingListener(t *testing.T) (string, *atomic.Int64) {
	t.Helper()

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	accepts := new(atomic.Int64)
	done := make(chan struct{})

	go func() {
		defer close(done)

		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}

			accepts.Add(1)

			if cerr := c.Close(); cerr != nil {
				return
			}
		}
	}()

	t.Cleanup(func() {
		if cerr := ln.Close(); cerr != nil {
			t.Error(cerr)
		}

		<-done
	})

	return portOf(t, ln.Addr()), accepts
}

// closedPort returns a port of loopback with no listener.
func closedPort(t *testing.T) string {
	t.Helper()

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	port := portOf(t, ln.Addr())

	if err = ln.Close(); err != nil {
		t.Fatal(err)
	}

	return port
}

func portOf(t *testing.T, addr net.Addr) string {
	t.Helper()

	_, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		t.Fatal(err)
	}

	return port
}

// seen is one request that a server got.
type seen struct {
	method string
	host   string
	path   string
	// authorization is the value of the header Authorization.
	authorization string
}

// gitHost is one server of a test, under a host name. It records each
// request before its handler answers.
type gitHost struct {
	// host is the name with the port, and base is the https address.
	host  string
	base  string
	roots *x509.CertPool
	next  http.Handler

	mu   sync.Mutex
	reqs []seen
	// tokenHost is the host that can get the token: the host of the git
	// address of the connection. Empty means that this server gets no
	// token.
	tokenHost string
}

func (g *gitHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.reqs = append(g.reqs, seen{
		method: r.Method, host: r.Host, path: r.URL.RequestURI(), authorization: r.Header.Get("Authorization"),
	})
	g.mu.Unlock()

	g.next.ServeHTTP(w, r)
}

// requests returns the requests that the server got.
func (g *gitHost) requests() []seen {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]seen(nil), g.reqs...)
}

// authorized returns the number of requests with the header Authorization.
func (g *gitHost) authorized() int {
	n := 0

	for _, r := range g.requests() {
		if r.authorization != "" {
			n++
		}
	}

	return n
}

// givesToken marks the server as the host of the git address of the
// connection, so that it can get the token.
func (g *gitHost) givesToken() *gitHost {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.tokenHost = g.host

	return g
}

// checkAuthorization fails the test when a request with the header
// Authorization came under another host name than the host of the git
// address.
func (g *gitHost) checkAuthorization(t *testing.T) {
	t.Helper()

	g.mu.Lock()
	defer g.mu.Unlock()

	for _, r := range g.reqs {
		if r.authorization != "" && (g.tokenHost == "" || !strings.EqualFold(r.host, g.tokenHost)) {
			t.Errorf("%s %s for the host %s carried the header Authorization, and it is not the git address",
				r.method, r.path, r.host)
		}
	}
}

// serve starts a TLS server for next under the host name name, which the
// certificate of httptest must hold: example.com or a name below it.
func serve(t *testing.T, name string, next http.Handler) *gitHost {
	t.Helper()

	g := &gitHost{host: "", base: "", roots: x509.NewCertPool(), next: next, mu: sync.Mutex{}, reqs: nil, tokenHost: ""}

	srv := httptest.NewUnstartedServer(g)
	// A test that breaks the connection makes the server log an error.
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)

	g.roots.AddCert(srv.Certificate())
	g.host = name + ":" + portOf(t, srv.Listener.Addr())
	g.base = "https://" + g.host

	return g
}

// servePlain starts a server with no TLS for next.
func servePlain(t *testing.T, name string, next http.Handler) *gitHost {
	t.Helper()

	g := &gitHost{host: "", base: "", roots: x509.NewCertPool(), next: next, mu: sync.Mutex{}, reqs: nil, tokenHost: ""}

	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)

	g.host = name + ":" + portOf(t, srv.Listener.Addr())
	g.base = "http://" + g.host

	return g
}

// needsToken answers 401 to a request that does not carry the token of the
// fake forge as Basic authentication.
func needsToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != testUser || password != fakeToken() {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		next.ServeHTTP(w, r)
	})
}

// repo is a repository on the disk, served by the smart HTTP server of git
// itself, "git http-backend", so that the tests check the adapter against
// the reference server and not only against a script.
type repo struct {
	root   string
	format source.ObjectFormat
	// head is the commit of the branch, and first is its parent.
	head  string
	first string
}

// newRepo makes the repository acme/infra.git with two commits, with the
// objects of format. It skips the test on a machine with no git.
func newRepo(t *testing.T, format source.ObjectFormat) *repo {
	t.Helper()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git program on this machine")
	}

	r := &repo{root: t.TempDir(), format: format, head: "", first: ""}
	work := filepath.Join(r.root, "work")
	owner := filepath.Join(r.root, "acme")

	writeFile(t, filepath.Join(work, "main.tf"), "resource \"null_resource\" \"a\" {}\n")
	writeFile(t, filepath.Join(work, "modules", "net", "vpc.tf"), strings.Repeat("# network\n", 4000))
	r.git(t, exec.CommandContext(t.Context(), "git", "init", "--quiet", "--initial-branch=main", "."), work, nil)
	r.git(t, exec.CommandContext(t.Context(), "git", "add", "."), work, nil)
	r.git(t, exec.CommandContext(t.Context(), "git", "commit", "--quiet", "-m", "first"), work, nil)
	r.first = strings.TrimSpace(r.git(t, exec.CommandContext(t.Context(), "git", "rev-parse", "HEAD"), work, nil))

	writeFile(t, filepath.Join(work, "main.tf"), "resource \"null_resource\" \"b\" {}\n")
	writeFile(t, filepath.Join(work, "random.bin"), string(pseudoRandom(300_000)))
	r.git(t, exec.CommandContext(t.Context(), "git", "add", "."), work, nil)
	r.git(t, exec.CommandContext(t.Context(), "git", "commit", "--quiet", "-m", "second"), work, nil)
	r.head = strings.TrimSpace(r.git(t, exec.CommandContext(t.Context(), "git", "rev-parse", "HEAD"), work, nil))

	if err := os.MkdirAll(owner, 0o700); err != nil {
		t.Fatal(err)
	}

	r.git(t, exec.CommandContext(t.Context(), "git", "clone", "--quiet", "--bare", "../work", "infra.git"), owner, nil)

	return r
}

// ServeHTTP runs "git http-backend" for one request, as a CGI program: the
// request goes in through the environment and the input, and the output is
// the header and the body of the answer.
func (r *repo) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	var out bytes.Buffer

	cmd := exec.CommandContext(req.Context(), "git", "http-backend")
	cmd.Stdin = req.Body
	cmd.Stdout = &out
	cmd.Env = append(r.gitEnv(),
		"GIT_PROJECT_ROOT="+r.root, "GIT_HTTP_EXPORT_ALL=1", "GATEWAY_INTERFACE=CGI/1.1",
		"REQUEST_METHOD="+req.Method, "PATH_INFO="+req.URL.Path, "QUERY_STRING="+req.URL.RawQuery,
		"CONTENT_TYPE="+req.Header.Get("Content-Type"), "CONTENT_LENGTH="+strconv.FormatInt(req.ContentLength, 10),
		"HTTP_GIT_PROTOCOL="+req.Header.Get("Git-Protocol"), "REMOTE_ADDR=127.0.0.1",
	)

	// git ends with an error status after a refusal that it wrote to the
	// answer, so only a program with no output is a fault.
	if err := cmd.Run(); err != nil && out.Len() == 0 {
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	answer := bufio.NewReader(&out)

	header, err := textproto.NewReader(answer).ReadMIMEHeader()
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)

		return
	}

	status := http.StatusOK

	// The header Status of a CGI answer starts with the status code.
	if code, _, _ := strings.Cut(header.Get("Status"), " "); code != "" {
		if status, err = strconv.Atoi(code); err != nil {
			status = http.StatusBadGateway
		}
	}

	header.Del("Status")
	maps.Copy(w.Header(), header)
	w.WriteHeader(status)

	if _, err = io.Copy(w, answer); err != nil {
		return
	}
}

// gitEnv returns the environment of a git program of a test: a fixed
// identity, no configuration of the machine, and the object format of r for
// a new repository.
func (r *repo) gitEnv() []string {
	return append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_DEFAULT_HASH="+string(r.format),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
	)
}

// git runs the git command cmd in dir with the input stdin, and returns its
// output. Each command has fixed arguments: the values of a test go in
// through the directory, the environment and the input.
func (r *repo) git(t *testing.T, cmd *exec.Cmd, dir string, stdin []byte) string {
	t.Helper()

	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Env = r.gitEnv()

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(cmd.Args, " "), err, out)
	}

	return string(out)
}

// request returns the request for commit of the repository of the test,
// given as repository, in the object format of r.
func (r *repo) request(repository, commit string) source.Request {
	req := request(repository, commit)
	req.Format = r.format

	return req
}

// pseudoRandom returns n bytes that do not compress, the same on each run.
func pseudoRandom(n int) []byte {
	out := make([]byte, 0, n+sha256.Size)
	block := sha256.Sum256([]byte("seed"))

	for len(out) < n {
		out = append(out, block[:]...)
		block = sha256.Sum256(block[:])
	}

	return out[:n]
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// checkPack indexes pack in a new repository with git, and checks that the
// repository holds commit, complete, with no other commit.
func (r *repo) checkPack(t *testing.T, pack []byte, commit string) {
	t.Helper()

	dir := t.TempDir()
	ctx := t.Context()

	r.git(t, exec.CommandContext(ctx, "git", "init", "--quiet", "--bare", "."), dir, nil)
	// The pack is shallow: tell git that the commit has no parent here.
	// Then git checks each object, and every object that the commit
	// reaches must be there.
	writeFile(t, filepath.Join(dir, "shallow"), commit+"\n")
	r.git(t, exec.CommandContext(ctx, "git", "index-pack", "--stdin", "--fsck-objects"), dir, pack)
	r.git(t, exec.CommandContext(ctx, "git", "update-ref", "--stdin"), dir,
		[]byte("create refs/heads/main "+commit+"\n"))
	r.git(t, exec.CommandContext(ctx, "git", "fsck", "--strict", "--full"), dir, nil)

	commits := strings.Fields(r.git(t, exec.CommandContext(ctx, "git", "rev-list", "main"), dir, nil))
	if len(commits) != 1 || commits[0] != commit {
		t.Fatalf("the pack holds the commits %v, want only %s", commits, commit)
	}

	files := r.git(t, exec.CommandContext(ctx, "git", "ls-tree", "-r", "--name-only", "main"), dir, nil)
	if !strings.Contains(files, "modules/net/vpc.tf") || !strings.Contains(files, "random.bin") {
		t.Fatalf("the tree of %s holds:\n%s", commit, files)
	}
}

// send writes text to the client of a server of a test. A client that
// closed the connection is not a fault of the test.
func send(w io.Writer, text string) {
	if _, err := io.WriteString(w, text); err != nil {
		return
	}
}

// drain reads the body of r to its end: the client waits for the answer
// until the server read the request.
func drain(r *http.Request) {
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return
	}
}

// The content types and the special packets of the smart HTTP transport.
const (
	typeAdvert = "application/x-git-upload-pack-advertisement"
	typeResult = "application/x-git-upload-pack-result"
	flush      = "0000"
	// maxData is the largest data part of a pkt-line.
	maxData       = 65516
	packHeaderLen = 12
	sha1Len       = 20
)

// scriptedCommit is a valid SHA-1 object ID for a scripted Git host.
func scriptedCommit() string {
	return strings.Repeat("a", 40)
}

// pkt returns the pkt-line with the data part s.
func pkt(s string) string {
	return fmt.Sprintf("%04x%s", len(s)+4, s)
}

// goodAdvert returns the capability advertisement of protocol version 2 of
// a Git host with a SHA-1 repository.
func goodAdvert() string {
	return pkt("version 2\n") + pkt("agent=git/2.50.0\n") + pkt("ls-refs=unborn\n") +
		pkt("fetch=shallow wait-for-done filter\n") + pkt("server-option\n") + pkt("object-format=sha1\n") + flush
}

// smallPack returns the smallest SHA-1 pack: the header of a pack of
// version 2 with no object, and a trailer. The client checks only the
// header and the size.
func smallPack() string {
	p := make([]byte, minPack)
	copy(p, "PACK\x00\x00\x00\x02\x00\x00\x00\x00")

	return string(p)
}

// minPack is the size of the smallest SHA-1 pack: the header and the
// trailer.
const minPack = packHeaderLen + sha1Len

// packAnswer returns the answer to the command fetch that holds pack and
// nothing more.
func packAnswer(pack string) string {
	var b strings.Builder

	b.WriteString(pkt("packfile\n"))

	for pack != "" {
		n := min(len(pack), maxData-1)
		b.WriteString(pkt("\x01" + pack[:n]))
		pack = pack[n:]
	}

	b.WriteString(flush)

	return b.String()
}

// canned is one answer of a scripted Git host.
type canned struct {
	status      int
	contentType string
	body        string
	// location is the header Location of a redirect.
	location string
}

func (c canned) write(w http.ResponseWriter) {
	if c.location != "" {
		w.Header().Set("Location", c.location)
	}

	w.Header().Set("Content-Type", c.contentType)
	w.WriteHeader(c.status)

	send(w, c.body)
}

// script is a Git host with no git: it answers the GET with advert and the
// POST with answer.
type script struct {
	advert canned
	answer canned
}

// goodScript returns a Git host that serves the smallest pack.
func goodScript() script {
	return script{
		advert: canned{status: http.StatusOK, contentType: typeAdvert, body: goodAdvert(), location: ""},
		answer: canned{
			status: http.StatusOK, contentType: typeResult, body: packAnswer(smallPack()), location: "",
		},
	}
}

func (s script) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	drain(r)

	if r.Method == http.MethodPost {
		s.answer.write(w)

		return
	}

	s.advert.write(w)
}

// withAdvert returns s with another answer to the GET.
func (s script) withAdvert(status int, contentType, body string) script {
	s.advert = canned{status: status, contentType: contentType, body: body, location: ""}

	return s
}

// withAnswer returns s with another answer to the POST.
func (s script) withAnswer(status int, contentType, body string) script {
	s.answer = canned{status: status, contentType: contentType, body: body, location: ""}

	return s
}

// stalls is a Git host that stops to answer. It answers the GET first when
// afterAdvert is set. With headers set, it sends the header of the answer
// and then nothing. With part not empty, it sends part of the body first.
type stalls struct {
	afterAdvert bool
	headers     bool
	part        string
	// stop ends the wait when the test ends.
	stop chan struct{}
}

// serveStalls starts a Git host that stops to answer, as the type stalls
// describes it. The wait of its handler ends before the server closes.
func serveStalls(t *testing.T, afterAdvert, headers bool, part string) *gitHost {
	t.Helper()

	s := &stalls{afterAdvert: afterAdvert, headers: headers, part: part, stop: make(chan struct{})}
	host := serve(t, "example.com", s)

	t.Cleanup(func() { close(s.stop) })

	return host
}

func (s *stalls) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	drain(r)

	contentType := typeAdvert

	if r.Method == http.MethodPost {
		contentType = typeResult
	} else if s.afterAdvert {
		goodScript().advert.write(w)

		return
	}

	if s.headers {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusOK)

		send(w, s.part)

		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}

	select {
	case <-r.Context().Done():
	case <-s.stop:
	}
}
