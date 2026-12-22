package gitwire_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"unicode"

	"opendustpan.org/opendustpan/internal/gitwire"
)

// The address of the fake Git host, and the special packets of the
// pkt-line format.
const (
	fakeHost    = "git.example.com"
	fakeRepo    = "https://" + fakeHost + "/acme/infra.git"
	fakeUser    = "fetcher"
	flush       = "0000"
	delim       = "0001"
	responseEnd = "0002"
	typeAdvert  = "application/x-git-upload-pack-advertisement"
	typeRequest = "application/x-git-upload-pack-request"
	typeResult  = "application/x-git-upload-pack-result"
	// maxData is the largest data part of a pkt-line.
	maxData = 65516
	// defaultMaxPack is the byte limit of a test that sets none.
	defaultMaxPack = 1 << 20
	packHeaderLen  = 12
)

// fakeSecret returns the secret of the test credential. The parts are joined
// at run time, so the source holds no text that looks like a real secret.
func fakeSecret() string {
	return "Zq7" + "-wire-" + "secret" + "-41x"
}

// commitOf returns a valid object ID of format.
func commitOf(format gitwire.ObjectFormat) string {
	if format == gitwire.SHA256 {
		return strings.Repeat("b", 64)
	}

	return strings.Repeat("a", 40)
}

// trailerOf returns the length of the trailer of a pack of format.
func trailerOf(format gitwire.ObjectFormat) int {
	if format == gitwire.SHA256 {
		return 32
	}

	return 20
}

// pkt returns the pkt-line with the data part s.
func pkt(s string) string {
	return fmt.Sprintf("%04x%s", len(s)+4, s)
}

// band returns the pkt-line of the side-band stream code with payload.
func band(code byte, payload string) string {
	return pkt(string([]byte{code}) + payload)
}

// advert returns a capability advertisement of protocol version 2 with the
// capability lines caps.
func advert(caps ...string) string {
	var b strings.Builder

	b.WriteString(pkt("version 2\n"))

	for _, c := range caps {
		b.WriteString(pkt(c + "\n"))
	}

	b.WriteString(flush)

	return b.String()
}

// advertFor returns the advertisement of a Git host with a repository of
// format, as git 2.50 sends it.
func advertFor(format gitwire.ObjectFormat) string {
	return advert("agent=git/2.50.0", "ls-refs=unborn", "fetch=shallow wait-for-done filter", "server-option",
		"object-format="+string(format))
}

// packOf returns size bytes that start with the header of a pack of version
// 2 with no object. The client checks only the header and the size.
func packOf(size int) string {
	p := make([]byte, max(size, packHeaderLen))
	copy(p, "PACK\x00\x00\x00\x02\x00\x00\x00\x00")

	return string(p[:size])
}

// minPack returns the smallest pack of format: the header and the trailer.
func minPack(format gitwire.ObjectFormat) string {
	return packOf(packHeaderLen + trailerOf(format))
}

// bands returns pack as side-band packets of stream 1, each with at most
// chunk bytes of pack.
func bands(pack string, chunk int) string {
	var b strings.Builder

	for pack != "" {
		n := min(len(pack), chunk)
		b.WriteString(band(1, pack[:n]))
		pack = pack[n:]
	}

	return b.String()
}

// packAnswer returns the answer to the command fetch that holds pack and
// nothing more.
func packAnswer(pack string) string {
	return pkt("packfile\n") + bands(pack, maxData-1) + flush
}

// canned is one answer of the fake Git host.
type canned struct {
	status      int
	contentType string
	body        func() io.Reader
}

// text returns the answer with the status 200, contentType and body.
func text(contentType, body string) canned {
	return canned{status: http.StatusOK, contentType: contentType, body: func() io.Reader {
		return strings.NewReader(body)
	}}
}

// sent is one request that the fake Git host received.
type sent struct {
	method string
	url    string
	header http.Header
	body   []byte
}

// fakeDoer is a Git host with no network: it answers the GET with advert
// and the POST with answer, and it records each request.
type fakeDoer struct {
	advert canned
	answer canned

	mu    sync.Mutex
	calls []sent
}

func newFakeDoer(advertBody, answerBody string) *fakeDoer {
	return &fakeDoer{
		advert: text(typeAdvert, advertBody),
		answer: text(typeResult, answerBody),
		mu:     sync.Mutex{},
		calls:  nil,
	}
}

// Do records req and returns the canned answer for its method, with the
// request set as net/http sets it.
func (d *fakeDoer) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte

	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, fmt.Errorf("read the request body: %w", err)
		}
	}

	d.mu.Lock()
	d.calls = append(d.calls, sent{
		method: req.Method, url: req.URL.String(), header: req.Header.Clone(), body: body,
	})
	d.mu.Unlock()

	c := d.advert
	if req.Method == http.MethodPost {
		c = d.answer
	}

	resp := new(http.Response)
	resp.Status = http.StatusText(c.status)
	resp.StatusCode = c.status
	resp.Proto = "HTTP/1.1"
	resp.ProtoMajor = 1
	resp.ProtoMinor = 1
	resp.Header = http.Header{}
	resp.Body = io.NopCloser(c.body())
	resp.ContentLength = -1
	resp.Request = req

	if c.contentType != "" {
		resp.Header.Set("Content-Type", c.contentType)
	}

	return resp, nil
}

// sentCalls returns the requests that the fake Git host received.
func (d *fakeDoer) sentCalls() []sent {
	d.mu.Lock()
	defer d.mu.Unlock()

	return append([]sent(nil), d.calls...)
}

// testCredential returns a credential for host with the fake secret.
func testCredential(tb testing.TB, host string) *gitwire.Credential {
	tb.Helper()

	cred, err := gitwire.NewCredential(host, fakeUser, []byte(fakeSecret()))
	if err != nil {
		tb.Fatal(err)
	}

	return &cred
}

// requestFor returns a valid request for the fake Git host, with the test
// credential, so that each test also proves that no error holds the secret.
func requestFor(tb testing.TB, format gitwire.ObjectFormat) gitwire.Request {
	tb.Helper()

	return gitwire.Request{
		Repository: fakeRepo,
		Commit:     commitOf(format),
		Format:     format,
		Credential: testCredential(tb, fakeHost),
		MaxPack:    defaultMaxPack,
	}
}

// outcome is the result of one fetch and the bytes that the writer got.
type outcome struct {
	res     gitwire.Result
	err     error
	written []byte
}

// fetch runs one fetch of req with doer, and checks what holds for every
// fetch: no error holds the secret, an error comes with the zero result, a
// result tells the truth about the bytes that the writer got, and the
// writer never gets more than the byte limit.
func fetch(tb testing.TB, doer http.RoundTripper, req gitwire.Request) outcome {
	tb.Helper()

	client, err := gitwire.NewClient(clientOf(doer), 0)
	if err != nil {
		tb.Fatal(err)
	}

	return fetchWith(tb, client, req)
}

func fetchWith(tb testing.TB, client *gitwire.Client, req gitwire.Request) outcome {
	tb.Helper()

	var w bytes.Buffer

	res, err := client.Fetch(tb.Context(), req, &w)
	out := outcome{res: res, err: err, written: w.Bytes()}

	checkOutcome(tb, req, out)

	return out
}

// checkOutcome checks the rules that hold for every fetch.
func checkOutcome(tb testing.TB, req gitwire.Request, out outcome) {
	tb.Helper()

	assertNoSecret(tb, out.err)

	if req.MaxPack > 0 && int64(len(out.written)) > req.MaxPack {
		tb.Fatalf("the writer got %d bytes, more than the limit of %d", len(out.written), req.MaxPack)
	}

	if out.err != nil {
		if out.res != (gitwire.Result{Size: 0, SHA256: ""}) {
			tb.Fatalf("Fetch = %+v with the error %v, want the zero result", out.res, out.err)
		}

		return
	}

	sum := sha256.Sum256(out.written)
	if out.res.Size != int64(len(out.written)) || out.res.SHA256 != hex.EncodeToString(sum[:]) {
		tb.Fatalf("Fetch = size %d hash %s; the writer got %d bytes with the hash %x", out.res.Size,
			out.res.SHA256, len(out.written), sum)
	}

	if !bytes.HasPrefix(out.written, []byte("PACK")) {
		tb.Fatalf("Fetch gave no error for %d bytes that do not start with the pack signature", len(out.written))
	}
}

// assertNoSecret fails the test when a text form of err holds the fake
// secret, as it is or in the encoding of the Authorization header.
func assertNoSecret(tb testing.TB, err error) {
	tb.Helper()

	if err == nil {
		return
	}

	for _, form := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
		assertTextHasNoSecret(tb, form)
	}
}

// assertTextHasNoSecret fails the test when s holds the fake secret.
func assertTextHasNoSecret(tb testing.TB, s string) {
	tb.Helper()

	basic := base64.StdEncoding.EncodeToString([]byte(fakeUser + ":" + fakeSecret()))

	for _, form := range []string{fakeSecret(), basic, base64.StdEncoding.EncodeToString([]byte(fakeSecret()))} {
		if strings.Contains(s, form) {
			tb.Fatalf("the text %q holds the secret", s)
		}
	}
}

// assertClean fails the test when the text of err holds a control
// character or is longer than limit bytes.
func assertClean(tb testing.TB, err error, limit int) {
	tb.Helper()

	msg := err.Error()
	if len(msg) > limit {
		tb.Fatalf("the error text has %d bytes, more than %d", len(msg), limit)
	}

	if i := strings.IndexFunc(msg, unicode.IsControl); i >= 0 {
		tb.Fatalf("the error text %q holds a control character at byte %d", msg, i)
	}
}

// clientOf returns an HTTP client that sends each request with rt and with
// no network.
func clientOf(rt http.RoundTripper) *http.Client {
	return &http.Client{Transport: rt, CheckRedirect: nil, Jar: nil, Timeout: 0}
}
