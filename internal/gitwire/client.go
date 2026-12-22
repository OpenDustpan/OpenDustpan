package gitwire

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// DefaultIdleTimeout is the idle time of a client that sets none.
const DefaultIdleTimeout = time.Minute

// The addresses and the headers of the smart HTTP transport.
const (
	schemeHTTPS       = "https"
	pathInfoRefs      = "/info/refs"
	queryService      = "service=git-upload-pack"
	pathUploadPack    = "/git-upload-pack"
	headerGitProtocol = "Git-Protocol"
	protocolVersion2  = "version=2"
	typeAdvertisement = "application/x-git-upload-pack-advertisement"
	typeRequest       = "application/x-git-upload-pack-request"
	typeResult        = "application/x-git-upload-pack-result"
	// userAgent starts with "git/", as some Git hosts ask of a client of
	// the smart HTTP transport.
	userAgent = "git/2.0 (OpenDustpan source fetch)"
	agentName = "opendustpan"
)

// Client fetches packs from Git hosts.
type Client struct {
	http *http.Client
	idle time.Duration
}

// NewClient returns a client that sends its requests with a copy of hc that
// follows no redirect, whatever the redirect rule of hc is. The client of a
// server gives an hc that applies the outbound address rules. The client
// stops a fetch when the Git host sends no byte for idle. An idle time of
// zero is DefaultIdleTimeout. It returns ErrInvalid for a nil hc or a
// negative idle time.
func NewClient(hc *http.Client, idle time.Duration) (*Client, error) {
	if hc == nil || idle < 0 {
		return nil, fmt.Errorf("%w: a client needs an HTTP client and an idle time that is not negative",
			ErrInvalid)
	}

	if idle == 0 {
		idle = DefaultIdleTimeout
	}

	own := *hc
	own.CheckRedirect = refuseRedirect(hc.CheckRedirect)

	return &Client{http: &own, idle: idle}, nil
}

// refuseRedirect returns a redirect rule that refuses every redirect with
// ErrRedirect. It keeps the error of the rule inner, so that a caller still
// sees the refusal of its own rule.
//
// net/http sends the Authorization header again after a redirect to the same
// host name, also on another port or with no TLS. So the client must refuse
// the redirect before the second request, and not only the answer to it.
func refuseRedirect(inner func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if inner != nil {
			if err := inner(req, via); err != nil && !errors.Is(err, http.ErrUseLastResponse) {
				return fmt.Errorf("%w: %w", ErrRedirect, err)
			}
		}

		return ErrRedirect
	}
}

// Request asks for the pack of one commit of one repository.
type Request struct {
	// Repository is the https URL of the repository, with no user name,
	// query, fragment or '%'.
	Repository string
	// Commit is the object ID of the commit, in lowercase hex digits.
	Commit string
	// Format is the object format of the repository.
	Format ObjectFormat
	// Credential is the credential for the host of Repository. Nil sends
	// none.
	Credential *Credential
	// MaxPack is the largest pack in bytes.
	MaxPack int64
}

// base checks r and returns the URL of the repository with no "/" at its
// end. It returns ErrInvalid for a request that Fetch must not send.
func (r *Request) base() (*url.URL, error) {
	u, err := url.Parse(r.Repository)

	switch {
	case err != nil || !plainHTTPS(u) || strings.ContainsAny(r.Repository, "?#%"):
		return nil, fmt.Errorf("%w: the repository must be an https URL with a host and with no user name, "+
			"query, fragment or '%%'", ErrInvalid)
	case !r.Format.validObjectID(r.Commit):
		return nil, fmt.Errorf("%w: the commit is not an object ID of the object format", ErrInvalid)
	case r.MaxPack <= 0:
		return nil, fmt.Errorf("%w: the largest pack must be more than 0 bytes", ErrInvalid)
	case r.Credential != nil && !strings.EqualFold(r.Credential.host, u.Host):
		return nil, fmt.Errorf("%w: the credential is for another host than the repository", ErrInvalid)
	}

	u.Path = strings.TrimSuffix(u.Path, "/")

	return u, nil
}

// plainHTTPS reports whether u is an https URL with a host, and with no
// user name, query or fragment.
func plainHTTPS(u *url.URL) bool {
	return u.Scheme == schemeHTTPS && u.Host != "" && u.Opaque == "" && u.User == nil && u.RawQuery == "" &&
		!u.ForceQuery && u.Fragment == ""
}

// Fetch asks the Git host of req for the commit with depth 1, and writes
// the raw pack to w as it arrives. The pack holds the commit and every tree
// and blob that the commit reaches. Fetch does not check the objects of the
// pack: the reader of the pack does.
//
// It returns ErrInvalid before any request for a request that is not valid,
// ErrUnsupported for a Git host that cannot serve the fetch, ErrRemote with
// the message of the Git host for a fetch that it refused, ErrTooLarge
// after req.MaxPack bytes, ErrRedirect for a redirect, ErrStalled for a
// host that stops to send, ErrProtocol for an answer that breaks the
// protocol, a *StatusError for an HTTP status other than 200, and a
// *WriteError for an error of w. After an error, w can hold a part of a
// pack.
func (c *Client) Fetch(ctx context.Context, req Request, w io.Writer) (Result, error) {
	base, err := req.base()
	if err != nil {
		return Result{}, err
	}

	ad, err := c.discover(ctx, base, req.Credential)
	if err != nil {
		return Result{}, err
	}

	if checkErr := ad.check(req.Format); checkErr != nil {
		return Result{}, checkErr
	}

	target := *base
	target.Path += pathUploadPack

	resp, err := c.send(ctx, &call{
		method: http.MethodPost,
		target: &target,
		body:   bytes.NewReader(fetchRequest(&ad, req.Commit)),
		accept: typeResult,
		cred:   req.Credential,
	})
	if err != nil {
		return Result{}, err
	}

	res, err := readFetch(resp.Body, w, req.Format, req.MaxPack)
	if finishErr := finish(err, resp.Body.Close()); finishErr != nil {
		return Result{}, finishErr
	}

	return res, nil
}

// discover sends the first request of the smart HTTP transport and reads
// the capability advertisement.
func (c *Client) discover(ctx context.Context, base *url.URL, cred *Credential) (advertisement, error) {
	target := *base
	target.Path += pathInfoRefs
	target.RawQuery = queryService

	resp, err := c.send(ctx, &call{
		method: http.MethodGet, target: &target, body: http.NoBody, accept: typeAdvertisement, cred: cred,
	})
	if err != nil {
		return advertisement{}, err
	}

	ad, err := readAdvertisement(resp.Body)

	return ad, finish(err, resp.Body.Close())
}

// fetchRequest returns the body of the command fetch for one commit with
// depth 1. It asks for a pack that holds every object, so it sends no
// "thin-pack" and no filter. The line "done" ends the negotiation: the
// client has no object.
func fetchRequest(ad *advertisement, commit string) []byte {
	b := appendPkt(nil, "command=fetch\n")
	if ad.agent {
		b = appendPkt(b, "agent="+agentName+"\n")
	}

	if ad.hasObjectFormat {
		b = appendPkt(b, "object-format="+string(ad.objectFormat)+"\n")
	}

	b = append(b, delimiterPkt...)
	b = appendPkt(b, "no-progress\n")
	b = appendPkt(b, "ofs-delta\n")
	b = appendPkt(b, "want "+commit+"\n")
	b = appendPkt(b, "deepen 1\n")
	b = appendPkt(b, "done\n")

	return append(b, flushPkt...)
}

// call is one request of the smart HTTP transport.
type call struct {
	method string
	target *url.URL
	body   io.Reader
	// accept is the content type that the answer must have.
	accept string
	cred   *Credential
}

// send sends one request and returns the answer. Its body applies the
// idle time of the client, and the caller closes it. It returns ErrRedirect
// for a redirect, a *StatusError for another status than 200, and
// ErrUnsupported for an answer that does not have the content type of the
// call.
func (c *Client) send(ctx context.Context, x *call) (*http.Response, error) {
	ctx, cancel := context.WithCancel(ctx)
	body := &idleBody{
		body: http.NoBody, cancel: cancel, idle: c.idle, stalled: atomic.Bool{}, ended: ctx.Err, timer: nil,
	}
	// The timer runs only while the client waits for the Git host: from here
	// to the answer, and then in each Read of the body.
	body.timer = time.AfterFunc(c.idle, body.stall)

	req, err := http.NewRequestWithContext(ctx, x.method, x.target.String(), x.body)
	if err != nil {
		return nil, finish(fmt.Errorf("%w: %w", ErrInvalid, err), body.Close())
	}

	req.Header.Set(headerGitProtocol, protocolVersion2)
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", x.accept)

	if x.method == http.MethodPost {
		req.Header.Set("Content-Type", typeRequest)
	}

	// Defense in depth: Request.base refuses a credential for another host,
	// and the client follows no redirect. This check stays so
	// that no request of this client carries a credential to another host
	// or without TLS, also after a change of its callers.
	if x.cred != nil && x.cred.matches(req) {
		req.SetBasicAuth(x.cred.username, string(x.cred.secret))
	}

	resp, err := c.http.Do(req)
	body.timer.Stop()

	if err != nil {
		return nil, finish(fmt.Errorf("%s %s: %w", x.method, x.target.Redacted(), body.cause(err)), body.Close())
	}

	body.body, resp.Body = resp.Body, body

	// An answer can arrive when the idle time or the context has already
	// ended the request. It is then not the cause of the end, so the client
	// does not judge it: the caller tries again after a limit, and never
	// after a refused answer.
	if ended := ctx.Err(); ended != nil {
		return nil, finish(fmt.Errorf("%s %s: %w", x.method, x.target.Redacted(), body.cause(ended)), resp.Body.Close())
	}

	if err = checkAnswer(resp, x.target, x.accept); err != nil {
		return nil, finish(fmt.Errorf("%s %s: %w", x.method, x.target.Redacted(), err), resp.Body.Close())
	}

	return resp, nil
}

// checkAnswer checks the status, the origin and the content type of resp.
func checkAnswer(resp *http.Response, target *url.URL, want string) error {
	// Defense in depth: the redirect rule of the client refuses every
	// redirect. This check stays so that the client reads no answer of
	// another address also when that rule changes.
	if resp.Request != nil && resp.Request.URL != nil && resp.Request.URL.String() != target.String() {
		return fmt.Errorf("%w: the answer came from another address", ErrRedirect)
	}

	switch {
	case resp.StatusCode >= http.StatusMultipleChoices && resp.StatusCode < http.StatusBadRequest:
		return fmt.Errorf("%w (HTTP status %d)", ErrRedirect, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return &StatusError{Code: resp.StatusCode}
	}

	if got, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || got != want {
		return fmt.Errorf("%w: the answer does not have the content type of the smart HTTP transport",
			ErrUnsupported)
	}

	return nil
}

// idleBody is the body of one answer, with the idle time of the client: a
// Read that gets no byte for the idle time ends the request.
type idleBody struct {
	body    io.ReadCloser
	cancel  context.CancelFunc
	idle    time.Duration
	stalled atomic.Bool
	// ended returns the error of the context of the request, or nil while
	// the request can go on.
	ended func() error
	// timer ends the request after the idle time. One timer serves every
	// Read, so a large pack makes no timer for each Read.
	timer *time.Timer
}

// Read reads from the body. The idle time runs only while the client waits
// for the Git host, not while the client writes the pack.
func (b *idleBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.idle)
	n, err := b.body.Read(p)
	b.timer.Stop()

	// The end of the idle time and the end of the context of the caller
	// close the connection, and the body can then report its end and not
	// the cause. That end is not the end of the answer, so the error of
	// each case must not match io.EOF.
	switch {
	case err == nil:
		return n, nil
	case b.stalled.Load():
		return n, fmt.Errorf("%w: the connection ended", ErrStalled)
	case b.ended() != nil:
		return n, fmt.Errorf("read the answer of the Git host: %w", b.ended())
	case errors.Is(err, io.EOF):
		return n, io.EOF
	default:
		return n, fmt.Errorf("read the answer of the Git host: %w", err)
	}
}

// Close ends the request and closes the body.
func (b *idleBody) Close() error {
	b.timer.Stop()
	b.cancel()

	if err := b.body.Close(); err != nil {
		return fmt.Errorf("close the answer of the Git host: %w", err)
	}

	return nil
}

// stall ends the request after the idle time.
func (b *idleBody) stall() {
	b.stalled.Store(true)
	b.cancel()
}

// cause returns ErrStalled, with err, for an error that the idle time
// caused, and err otherwise.
func (b *idleBody) cause(err error) error {
	if b.stalled.Load() {
		return fmt.Errorf("%w: %w", ErrStalled, err)
	}

	return err
}

// finish returns err, or the error of the close of the answer for a nil
// err.
func finish(err, closeErr error) error {
	if err != nil {
		return err
	}

	return closeErr
}
