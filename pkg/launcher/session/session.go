// Package session is the client side of the runner protocol for the
// launcher: it opens a job session with a handoff token and a key that it
// makes in memory, and signs each call of the session with that key. It
// never imports a transport: the caller gives a Transport, so the package
// links no HTTP client, SQL driver or forge.
package session

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Errors of a call. Each error of a call wraps one of them, and an *Error
// when the server answered.
var (
	// ErrRefused reports an answer of 400 or above that no other sentinel
	// names.
	ErrRefused = errors.New("the server refused the call")
	// ErrClaimLost reports the code claim-lost: the claim ended. The
	// launcher stops its work. It reports at most the result of a change.
	ErrClaimLost = errors.New("the claim of the session is lost")
	// ErrVersionUnsupported reports the code version-unsupported.
	ErrVersionUnsupported = errors.New("the server does not accept the release of the launcher")
	// ErrVersionAhead reports the code version-ahead: the server is older
	// than the launcher. The launcher retries with backoff.
	ErrVersionAhead = errors.New("the release of the launcher is newer than the server")
	// ErrSourceNotReady reports the code source-not-ready: the server still
	// gets the code of the job. The launcher asks again.
	ErrSourceNotReady = errors.New("the server does not have the source of the job yet")
	// ErrWrite reports that the launcher could not keep the source that came. A
	// retry does not help, for example on a full disk.
	ErrWrite = errors.New("the source could not be written")
	// ErrUnavailable reports a call that got no answer, or an answer of 429
	// or 503. A retry can succeed.
	ErrUnavailable = errors.New("the server is not available")
	// ErrInvalid reports an input that the client refuses before it sends
	// a call.
	ErrInvalid = errors.New("the session call is not valid")
)

// Request is one request of the runner protocol, before the transport
// sends it.
type Request struct {
	Method string
	// Path is the path of the request with its query, from the root of
	// the server.
	Path   string
	Body   []byte
	Header map[string]string
	// NewConn makes the transport use a new connection for this request, and
	// close it after the answer.
	NewConn bool
}

// Response is the answer to a Request.
type Response struct {
	Status int
	Body   []byte
	// RetryAfter is the value of the header Retry-After, or 0.
	RetryAfter time.Duration
}

// Transport sends one request to the server and returns its answer. It
// returns an error only when it got no answer. The error should be a SafeError:
// the client leaves out the text of any other one. The launcher binary gives an
// HTTPS transport.
type Transport interface {
	Do(ctx context.Context, req *Request) (*Response, error)
}

// SafeError is an error of a Transport with a text that a log can hold.
type SafeError interface {
	error
	// SafeText returns a text that holds no byte of the answer and no part of the
	// URL.
	SafeText() string
}

// Error is the refusal of a call by the server. It holds no text of the answer:
// a message can quote the request, which holds the handoff token.
type Error struct {
	Status int
	// Code is one of the Error constants of the runner protocol, or "unknown"
	// for any other code. For an answer with no code it is "unavailable" with
	// the status 429 or 5xx, and else empty.
	Code string
	// Supported is the range of the releases that the server accepts, for example
	// "1.6.x to 1.8.x", when Code is version-unsupported and the answer has a
	// range of exactly this form, else empty.
	Supported string
	// RetryAfter is the value of the header Retry-After of the answer, or 0.
	RetryAfter time.Duration
}

// Error returns the status and the code of the answer, and the range of the
// releases that the server accepts.
func (e *Error) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("the server answered %d", e.Status)
	}

	text := fmt.Sprintf("the server answered %d %s", e.Status, e.Code)
	if e.Supported != "" {
		text += ", and accepts the releases " + e.Supported
	}

	return text
}

// Is matches the sentinel of the code of e.
func (e *Error) Is(target error) bool {
	switch e.Code {
	case protocol.ErrorClaimLost:
		return target == ErrClaimLost
	case protocol.ErrorVersionUnsupported:
		return target == ErrVersionUnsupported
	case protocol.ErrorVersionAhead:
		return target == ErrVersionAhead
	case protocol.ErrorRateLimited, protocol.ErrorUnavailable:
		return target == ErrUnavailable
	case protocol.ErrorSourceNotReady:
		return target == ErrSourceNotReady
	default:
		return target == ErrRefused
	}
}

// Client is the base of the signed calls: the server, the transport and
// the release of the launcher.
type Client struct {
	// Server is the URL of the server, as the server knows its own URL.
	// The challenge of the exchange signs it.
	Server    string
	Transport Transport
	// Release is the release that the launcher sends in every request.
	Release string
	// Now returns the time of a proof. Nil takes time.Now.
	Now func() time.Time
	// StepUser is the user of the steps, sent in the session exchange, or nil
	// for the user of the launcher.
	StepUser *runner.StepUser
}

// nonceBytes is the length of the nonce of a proof, in bytes.
const nonceBytes = 16

// Sign returns the value of the proof header of a request: subject signs
// the method, the path and bodySHA256 at the time now with key.
func Sign(key ed25519.PrivateKey, subject string, signed runner.Signed, now time.Time) (string, error) {
	nonce := make([]byte, nonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("make the nonce of a proof: %w", err)
	}

	proof := runner.Proof{Subject: subject, At: now, Nonce: hex.EncodeToString(nonce), Signature: nil}
	proof.Signature = ed25519.Sign(key, runner.ProofInput(proof, signed))

	return fmt.Sprintf("v1 sub=%s t=%d n=%s sig=%s", subject, proof.At.UnixMilli(), proof.Nonce,
		base64.RawURLEncoding.EncodeToString(proof.Signature)), nil
}

// Signed sends a request with the proof of subject and key. A nil
// contentSHA256 signs the hash of the body. A non-nil one is the hash of a
// streamed upload: the request carries it in protocol.HeaderContentSHA256,
// and the proof signs it. It returns the answer of any status; the caller
// reads it.
func (c *Client) Signed(
	ctx context.Context, key ed25519.PrivateKey, subject string, req *Request, contentSHA256 []byte,
) (*Response, error) {
	header, err := c.signedHeader(key, subject, req, contentSHA256)
	if err != nil {
		return nil, err
	}

	return c.Send(ctx, &Request{
		Method: req.Method, Path: req.Path, Body: req.Body, Header: header, NewConn: req.NewConn,
	})
}

// Send sends req with the release header and no proof. It returns an error
// that wraps ErrUnavailable when the transport got no answer. The text of that
// error holds the call and the safe text of the failure only.
func (c *Client) Send(ctx context.Context, req *Request) (*Response, error) {
	resp, err := c.Transport.Do(ctx, c.released(req))
	if err != nil {
		return nil, fmt.Errorf("%w: %s %s: %w", ErrUnavailable, req.Method, req.Path, failedCall(err))
	}

	return resp, nil
}

// signedHeader returns the header of req with the proof of subject and key. See
// Signed for contentSHA256.
func (c *Client) signedHeader(
	key ed25519.PrivateKey, subject string, req *Request, contentSHA256 []byte,
) (map[string]string, error) {
	sum := contentSHA256
	if sum == nil {
		h := sha256.Sum256(req.Body)
		sum = h[:]
	}

	proof, err := Sign(key, subject, runner.Signed{Method: req.Method, PathQuery: req.Path, BodySHA256: sum},
		c.now())
	if err != nil {
		return nil, err
	}

	header := maps.Clone(req.Header)
	if header == nil {
		header = map[string]string{}
	}

	header[protocol.HeaderProof] = proof

	if contentSHA256 != nil {
		header[protocol.HeaderContentSHA256] = hex.EncodeToString(contentSHA256)
	}

	return header, nil
}

// released returns req with the release header.
func (c *Client) released(req *Request) *Request {
	header := maps.Clone(req.Header)
	if header == nil {
		header = map[string]string{}
	}

	header[protocol.HeaderRelease] = c.Release

	return &Request{Method: req.Method, Path: req.Path, Body: req.Body, Header: header, NewConn: req.NewConn}
}

// now returns the time of a proof.
func (c *Client) now() time.Time {
	if c.Now == nil {
		return time.Now()
	}

	return c.Now()
}

// Session is an open job session: its ID, its key and its assignment. The
// key stays in memory.
type Session struct {
	client *Client
	key    ed25519.PrivateKey
	// ID is the ID of the session.
	ID string
	// ExpiresAt and Lease are the end of the claim and its lease.
	ExpiresAt time.Time
	Lease     time.Duration
	// AssignmentVersion is the version of Assignment.
	AssignmentVersion int
	Assignment        protocol.Assignment
}

// rawStepUser encodes the step user for the session request, or nil for none.
func rawStepUser(u *runner.StepUser) (json.RawMessage, error) {
	if u == nil {
		return nil, nil
	}

	raw, err := json.Marshal(u)
	if err != nil {
		return nil, fmt.Errorf("encode the step user: %w", err)
	}

	return raw, nil
}

// Open makes a session key in memory and exchanges the handoff token for a
// job session. It returns an error that wraps ErrVersionUnsupported or
// ErrVersionAhead for a release that the server refuses, ErrUnavailable
// when the server did not answer, and ErrRefused for any other refusal.
// The error never holds the token, also when an answer quotes the request.
func Open(ctx context.Context, c *Client, handoff string) (*Session, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("make the session key: %w", err)
	}

	challenge := runner.SessionChallenge(c.Server, handoff, runner.Key{Public: pub, CreatedAt: time.Time{}})

	stepUser, err := rawStepUser(c.StepUser)
	if err != nil {
		return nil, err
	}

	body, err := json.Marshal(protocol.SessionRequest{
		HandoffToken: handoff, PublicKey: pub, Release: c.Release, Proof: ed25519.Sign(priv, challenge),
		StepUser: stepUser,
	})
	if err != nil {
		return nil, fmt.Errorf("encode the session exchange: %w", err)
	}

	// The subject of the proof of the exchange is the hash of the token,
	// so the server can keep its nonce before a session exists.
	tok := sha256.Sum256([]byte(handoff))

	resp, err := c.Signed(ctx, priv, hex.EncodeToString(tok[:]),
		&Request{Method: methodPost, Path: protocol.PathSession, Body: body, Header: jsonHeader(), NewConn: false}, nil)
	if err != nil {
		return nil, withoutToken(err, handoff)
	}

	if err = check(resp, statusOK); err != nil {
		return nil, fmt.Errorf("open the job session: %w", err)
	}

	var sess Session
	sess.client, sess.key = c, priv
	if err := sess.decodeResponse(ctx, resp.Body); err != nil {
		return nil, err
	}
	return &sess, nil
}

// ClaimKey returns the key of the claim that the session runs: its job and
// its phase. It fails when the assignment names no valid job or phase.
func (s *Session) ClaimKey() (string, error) {
	if !job.ValidStepName(s.Assignment.Job) || !job.ValidStepName(s.Assignment.Phase) {
		return "", fmt.Errorf("%w: the assignment names no valid claim", ErrInvalid)
	}

	return s.Assignment.Job + "/" + s.Assignment.Phase, nil
}

// HTTP methods and statuses that the protocol uses. The package names them
// so that it links no HTTP package.
const (
	methodGet       = "GET"
	methodPost      = "POST"
	methodPut       = "PUT"
	statusOK        = 200
	statusNoContent = 204
	statusError     = 400
	// statusTooManyRequests and statusServerError (and above) are the
	// statuses of a proxy or a load balancer that a retry can pass.
	statusTooManyRequests = 429
	statusServerError     = 500
)

// The header of a body and its value for raw bytes.
const (
	headerContentType = "Content-Type"
	contentBytes      = "application/octet-stream"
)

// jsonHeader returns the content type of a JSON body.
func jsonHeader() map[string]string {
	return map[string]string{headerContentType: "application/json"}
}

// check returns nil when resp has the status want, else an error that
// wraps the sentinel of its code.
func check(resp *Response, want int) error {
	if resp.Status == want {
		return nil
	}

	var body protocol.Error
	if resp.Status >= statusError && json.Unmarshal(resp.Body, &body) == nil && body.Code != "" {
		return &Error{
			Status:     resp.Status,
			Code:       knownCode(body.Code),
			Supported:  body.SupportedRange(),
			RetryAfter: resp.RetryAfter,
		}
	}

	// A proxy or a load balancer in front of the server answers 429 and
	// 5xx with no protocol body. A retry can succeed; the caller bounds the
	// retries.
	code := ""
	if resp.Status == statusTooManyRequests || resp.Status >= statusServerError {
		code = protocol.ErrorUnavailable
	}

	return &Error{Status: resp.Status, Code: code, Supported: "", RetryAfter: resp.RetryAfter}
}

// unknownCode replaces a code that is not a code of the runner protocol.
const unknownCode = "unknown"

// knownCode returns code when it is a code of the runner protocol, else
// unknownCode. Any other code is text of the server.
func knownCode(code string) string {
	switch code {
	case protocol.ErrorRequestAfterEnd,
		protocol.ErrorInvalid, protocol.ErrorBadProof, protocol.ErrorKeyExpired, protocol.ErrorRetired,
		protocol.ErrorGrantLost, protocol.ErrorTokenUsed, protocol.ErrorTokenExpired, protocol.ErrorNotFound,
		protocol.ErrorClaimLost, protocol.ErrorCanceled, protocol.ErrorConflict, protocol.ErrorSourceNotReady,
		protocol.ErrorPlanStale, protocol.ErrorTooLarge, protocol.ErrorVersionUnsupported, protocol.ErrorVersionAhead,
		protocol.ErrorRateLimited, protocol.ErrorUnavailable, protocol.ErrorWrongSessionKind,
		protocol.ErrorUnprocessable, protocol.ErrorForbidden, protocol.ErrorGone, protocol.ErrorIsolationRefused,
		protocol.ErrorRulesNotRenderable, protocol.ErrorNoUpstream, protocol.ErrorClaimBadBase,
		protocol.ErrorClaimEmptySet, protocol.ErrorClaimEnded, protocol.ErrorClaimLocked,
		protocol.ErrorClaimOverlap, protocol.ErrorClaimRequired, protocol.ErrorClaimStaleBase,
		protocol.ErrorClaimClosureUnproven, protocol.ErrorSourceFailed, protocol.ErrorProfileRefused:
		return code
	default:
		return unknownCode
	}
}

// unsafeFailure is the text of a failed call whose transport gives no safe text.
const unsafeFailure = "the call failed, and the text of the error is left out, because it can hold bytes of the answer"

// failedCallError is the failure of a call that got no answer.
type failedCallError struct {
	cause error
	text  string
}

// failedCall returns err with the text of its method SafeText, and with a fixed
// text for an error that has no such method: an HTTP client quotes the bytes of
// an answer that it cannot read, and they can hold a token that no mask knows.
func failedCall(err error) error {
	text := unsafeFailure
	if safe, ok := errors.AsType[SafeError](err); ok {
		text = safe.SafeText()
	}

	return &failedCallError{cause: err, text: text}
}

func (e *failedCallError) Error() string { return e.text }

// Format implements fmt.Formatter, so that no verb writes the cause.
func (e *failedCallError) Format(f fmt.State, verb rune) {
	text := e.text
	if verb == 'q' {
		text = strconv.Quote(text)
	}

	if _, err := io.WriteString(f, text); err != nil {
		// The package fmt keeps the error of the writer.
		return
	}
}

// Unwrap returns the cause, for errors.Is and errors.As. Its text is not safe.
func (e *failedCallError) Unwrap() error { return e.cause }

// withoutToken returns err with no token in its text.
//
// Defense in depth: Send writes only the safe text of an error, and the transport
// of the launcher makes that text from fixed words. This check does not rely on
// them, so that a transport whose safe text quotes the request does not put the
// token into the error.
func withoutToken(err error, token string) error {
	text := err.Error()
	if token == "" || !strings.Contains(text, token) {
		return err
	}

	return &failedCallError{cause: err, text: strings.ReplaceAll(text, token, "[masked]")}
}

// Post sends a signed POST of the session with a JSON body (nil sends
// none) and returns the answer of any status.
func (s *Session) Post(ctx context.Context, path string, body any) (*Response, error) {
	return s.send(ctx, path, body, false)
}

// Get sends a signed GET of the session, for example the read of a plan part,
// and returns the answer of any status. The proof signs the hash of the empty
// body.
func (s *Session) Get(ctx context.Context, path string) (*Response, error) {
	return s.client.Signed(
		ctx,
		s.key,
		s.ID,
		&Request{Method: methodGet, Path: path, Body: nil, Header: nil, NewConn: false},
		nil,
	)
}

// PutLogChunk uploads one chunk of a log and returns the answer of any
// status. The header and the proof carry the hash of the chunk.
func (s *Session) PutLogChunk(ctx context.Context, path string, chunk []byte) (*Response, error) {
	sum := sha256.Sum256(chunk)

	return s.client.Signed(ctx, s.key, s.ID, &Request{
		Method: methodPut,
		Path:   path,
		Body:   chunk,
		Header: map[string]string{headerContentType: contentBytes}, NewConn: false,
	}, sum[:])
}

// Renew renews the claim of the session.
func (s *Session) Renew(ctx context.Context) (protocol.RenewResponse, error) {
	var none protocol.RenewResponse

	resp, err := s.Post(ctx, protocol.PathSessionRenew, nil)
	if err != nil {
		return none, err
	}

	if err = check(resp, statusOK); err != nil {
		return none, fmt.Errorf("renew the claim: %w", err)
	}

	var rr protocol.RenewResponse
	if err = json.Unmarshal(resp.Body, &rr); err != nil {
		return none, fmt.Errorf("%w: the answer to the renewal is not valid", ErrRefused)
	}

	return rr, nil
}

// checkStep refuses a step name that is not valid, so that a name never
// changes the path of a call.
//
// Defense in depth: the server checks the name of the path too; this check
// stays so that a hostile name in an assignment never reaches a path.
func checkStep(step string) error {
	if !job.ValidStepName(step) {
		return fmt.Errorf("%w: the step name is not valid", ErrInvalid)
	}

	return nil
}

// BeginStep records the begin of the step.
func (s *Session) BeginStep(ctx context.Context, step string) error {
	if err := checkStep(step); err != nil {
		return err
	}

	return s.noContent(ctx, "begin the step", StepPath(protocol.PathSessionStepBegin, step, 0), nil)
}

// Credentials asks for the credentials of the step: its job token and the
// credential files of its profile. The answer holds secrets: the caller must
// mask them before it uses them.
func (s *Session) Credentials(ctx context.Context, step string) (protocol.CredentialsResponse, error) {
	var none protocol.CredentialsResponse

	if err := checkStep(step); err != nil {
		return none, err
	}

	resp, err := s.Post(ctx, protocol.PathSessionCredentials, protocol.CredentialsRequest{Step: step})
	if err != nil {
		return none, err
	}

	if err = check(resp, statusOK); err != nil {
		return none, fmt.Errorf("get the credentials of the step: %w", err)
	}

	var cr protocol.CredentialsResponse
	if err = json.Unmarshal(resp.Body, &cr); err != nil {
		return none, fmt.Errorf("%w: the answer to the credentials request is not valid", ErrRefused)
	}

	return cr, nil
}

// Variables gets the run variables of the job. The answer holds secrets: the
// caller must mask them before it starts a step. The error holds no part of the
// answer.
func (s *Session) Variables(ctx context.Context) (protocol.RunVariables, error) {
	var none protocol.RunVariables

	resp, err := s.Get(ctx, protocol.PathSessionVariables)
	if err != nil {
		return none, err
	}

	if err = check(resp, statusOK); err != nil {
		return none, fmt.Errorf("get the run variables: %w", err)
	}

	var got protocol.RunVariables
	if err = json.Unmarshal(resp.Body, &got); err != nil {
		return none, fmt.Errorf("%w: the answer with the run variables is not valid", ErrRefused)
	}

	return got, nil
}

// EndStep records the end of the step.
func (s *Session) EndStep(ctx context.Context, step string, end protocol.StepEnd) error {
	if err := checkStep(step); err != nil {
		return err
	}

	return s.noContent(ctx, "end the step", StepPath(protocol.PathSessionStepEnd, step, 0), end)
}

// PutLog stores the chunk seq of the log of the step.
func (s *Session) PutLog(ctx context.Context, step string, seq int, chunk []byte) error {
	if err := checkStep(step); err != nil {
		return err
	}

	resp, err := s.PutLogChunk(ctx, StepPath(protocol.PathSessionLog, step, seq), chunk)
	if err != nil {
		return err
	}

	if err = check(resp, statusNoContent); err != nil {
		return fmt.Errorf("store log chunk %d: %w", seq, err)
	}

	return nil
}

// Finish ends the phase with its outcome. It uses a new connection: a new
// connection makes a job proxy start a send of the records that wait, and the server
// takes no record after the end of the phase. The connection does not wait for that
// send.
func (s *Session) Finish(ctx context.Context, f protocol.Finish) error {
	resp, err := s.send(ctx, protocol.PathSessionFinish, f, true)
	if err != nil {
		return err
	}

	if err = check(resp, statusNoContent); err != nil {
		return fmt.Errorf("finish the phase: %w", err)
	}

	return nil
}

// send is Post, on a new connection when newConn is true.
func (s *Session) send(ctx context.Context, path string, body any, newConn bool) (*Response, error) {
	var raw []byte

	if body != nil {
		var err error

		if raw, err = json.Marshal(body); err != nil {
			return nil, fmt.Errorf("encode the body of %s: %w", path, err)
		}
	}

	return s.client.Signed(ctx, s.key, s.ID, &Request{
		Method: methodPost, Path: path, Body: raw, Header: jsonHeader(), NewConn: newConn,
	}, nil)
}

// noContent sends a signed POST and wants 204.
func (s *Session) noContent(ctx context.Context, what, path string, body any) error {
	resp, err := s.Post(ctx, path, body)
	if err != nil {
		return err
	}

	if err = check(resp, statusNoContent); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}

	return nil
}

// StepPath returns the path of a step route with the step and the chunk
// number filled in.
func StepPath(pattern, step string, seq int) string {
	return strings.NewReplacer("{step}", step, "{seq}", strconv.Itoa(seq)).Replace(pattern)
}

func (s *Session) refuseDisplay(ctx context.Context) error {
	var failure protocol.Finish
	failure.Message = protocol.ErrDisplay.Error()
	if err := s.Finish(ctx, failure); err != nil {
		return fmt.Errorf("%w: %w: report the refusal: %w", ErrRefused, protocol.ErrDisplay, err)
	}
	return fmt.Errorf("%w: %w", ErrRefused, protocol.ErrDisplay)
}

func (s *Session) decodeResponse(ctx context.Context, body []byte) error {
	// Read the session separately so a refused assignment can still report
	// the failure without using any step or credential from the assignment.
	var sr struct {
		protocol.SessionResponse

		Assignment json.RawMessage `json:"assignment"`
	}
	if err := json.Unmarshal(body, &sr); err != nil || sr.Session == "" || len(sr.Assignment) == 0 {
		return fmt.Errorf("%w: the answer to the session exchange is not a session", ErrRefused)
	}
	s.ID = sr.Session
	s.ExpiresAt, s.Lease, s.AssignmentVersion = sr.ExpiresAt, sr.Lease.Std(), sr.AssignmentVersion
	err := json.Unmarshal(sr.Assignment, &s.Assignment)
	if errors.Is(err, protocol.ErrDisplay) || (err == nil && s.Assignment.CheckDisplay() != nil) {
		return s.refuseDisplay(ctx)
	}
	if err != nil {
		return fmt.Errorf("%w: the assignment is not valid", ErrRefused)
	}
	return nil
}
