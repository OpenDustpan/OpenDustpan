package runnerproxysvc

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errOpenerInput is the error for an input that the opener client refuses
// before it sends a call.
var errOpenerInput = errors.New("the input of the proxy session open is not valid")

// errRefusedShape is the error for an answer with the right status and a body
// of another shape.
var errRefusedShape = errors.New("the answer of the server has another shape")

// The method and the statuses of the calls of the opener client. The package
// holds its own names, so that it links no HTTP package.
const (
	methodPost = "POST"

	statusOK        = 200
	statusNoContent = 204
	statusBadReq    = 400
	statusGone      = 404
)

// operationPattern is the allowlist of an operation ID in a path, and
// maxOperation is its longest value. The package keeps its own copy of the
// rule of the runner client, so that a hostile operation never reaches a
// path.
var operationPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// maxOperation is the longest operation ID that the opener puts in a path.
const maxOperation = 128

// OpenerClient is the client of the runner protocol routes for the proxy
// session of a claim. With the runner key of the claim it asks for the proxy
// handoff token, opens the proxy session with a key that it makes in memory,
// and reads the credential of the upstream proxy of the pool with the key of
// the proxy session. It implements Opener for a coordinator that starts the
// job proxy of a claim on its host.
//
// Each refusal of the server is an *OpenError, and the coordinator ends the
// claim failed on it. No error text holds a credential or a token.
type OpenerClient struct {
	client *session.Client
	// runnerID is the ID of the runner, the subject of the proof of the
	// runner key.
	runnerID string
	// key is the private key of the runner. It stays in memory.
	key ed25519.PrivateKey
}

// NewOpenerClient returns the opener client of a runner. The client holds
// the base of the signed calls: the server, the transport and the release.
func NewOpenerClient(client *session.Client, runnerID string, key ed25519.PrivateKey) *OpenerClient {
	return &OpenerClient{client: client, runnerID: runnerID, key: key}
}

// Open opens the proxy session of the claim of operation. It returns the
// assignment and the upstream credential, or an *OpenError for a refusal of
// the server, or another error for a call that got no answer or an answer
// that is not a session.
func (c *OpenerClient) Open(ctx context.Context, operation string) (Opened, error) {
	token, err := c.proxyHandoff(ctx, operation)
	if err != nil {
		return Opened{}, err
	}

	sess, err := c.openSession(ctx, token)
	if err != nil {
		return Opened{}, err
	}

	// A claim with no proxy rule has no job proxy, so nothing uses the credential.
	if !Needed(&sess.assignment) {
		return Opened{Assignment: sess.assignment, Upstream: nil, Records: nil}, nil
	}

	cred, found, err := c.upstreamCredential(ctx, sess)
	if err != nil {
		return Opened{}, err
	}

	var upstream *protocol.UpstreamCredentialResponse
	if found {
		upstream = cred
	}

	return Opened{
		Assignment: sess.assignment, Upstream: upstream, Records: NewSessionSender(c.client, sess.id, sess.key),
	}, nil
}

// Release gives the claim of operation back, with the proof of the runner key.
// A refusal of the server is an *OpenError. The reason and the exit code are
// the fields of protocol.ReleaseRequest.
func (c *OpenerClient) Release(ctx context.Context, operation string, r protocol.ReleaseRequest) error {
	// Defense in depth: the coordinator passes the operation of its claim, and
	// the server checks the path; this check stays so that a hostile operation
	// never reaches a path.
	if len(operation) > maxOperation || !operationPattern.MatchString(operation) {
		return fmt.Errorf("%w: the operation ID is not valid", errOpenerInput)
	}

	raw, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encode the release: %w", err)
	}

	path := strings.NewReplacer("{operation}", operation).Replace(protocol.PathClaimRelease)

	resp, err := c.client.Signed(ctx, c.key, c.runnerID, &session.Request{
		Method: methodPost, Path: path, Body: raw, Header: jsonContentType(), NewConn: false,
	}, nil)
	if err != nil {
		return fmt.Errorf("release the claim: %w", err)
	}

	if _, err = decodeAnswer(resp, statusNoContent); err != nil {
		return err
	}

	return nil
}

// proxyHandoff asks for the proxy handoff token of the claim of operation,
// with the proof of the runner key.
func (c *OpenerClient) proxyHandoff(ctx context.Context, operation string) (string, error) {
	// Defense in depth: the server makes the operation ID; this check stays
	// so that a hostile operation never reaches a path.
	if len(operation) > maxOperation || !operationPattern.MatchString(operation) {
		return "", fmt.Errorf("%w: the operation ID is not valid", errOpenerInput)
	}

	path := strings.NewReplacer("{operation}", operation).Replace(protocol.PathClaimProxyHandoff)

	resp, err := c.client.Signed(ctx, c.key, c.runnerID, &session.Request{
		Method: methodPost, Path: path, Body: nil, Header: nil, NewConn: false,
	}, nil)
	if err != nil {
		return "", fmt.Errorf("ask for the proxy handoff token: %w", err)
	}

	body, err := decodeAnswer(resp, statusOK)
	if err != nil {
		return "", err
	}

	var hr protocol.HandoffResponse
	if err := json.Unmarshal(body, &hr); err != nil || hr.HandoffToken == "" {
		return "", fmt.Errorf("the answer to the proxy handoff is not a handoff token: %w", errRefusedShape)
	}

	return hr.HandoffToken, nil
}

// openSession makes a key for the proxy session in memory and exchanges the
// proxy handoff token for the session, as the launcher exchanges its token
// for a job session.
func (c *OpenerClient) openSession(ctx context.Context, token string) (*proxySession, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("make the key of the proxy session: %w", err)
	}

	challenge := runner.SessionChallenge(c.client.Server, token, runner.Key{Public: pub, CreatedAt: time.Time{}})

	raw, err := json.Marshal(protocol.SessionRequest{
		HandoffToken: token, PublicKey: pub, Release: c.client.Release,
		Proof: ed25519.Sign(priv, challenge), StepUser: nil,
	})
	if err != nil {
		return nil, fmt.Errorf("encode the proxy session exchange: %w", err)
	}

	// The subject of the proof of the exchange is the hash of the token, so
	// the server can keep its nonce before a session exists.
	tok := sha256.Sum256([]byte(token))

	resp, err := c.client.Signed(ctx, priv, hex.EncodeToString(tok[:]), &session.Request{
		Method: methodPost, Path: protocol.PathProxySession, Body: raw, Header: jsonContentType(), NewConn: false,
	}, nil)
	if err != nil {
		// Defense in depth: the session client writes only the safe text of an
		// error, and the transport of the launcher makes that text from fixed
		// words. This check does not rely on them, so that a transport whose safe
		// text quotes the request does not put the token into the error.
		if strings.Contains(err.Error(), token) {
			err = session.ErrUnavailable
		}

		return nil, fmt.Errorf("open the proxy session: %w", err)
	}

	body, err := decodeAnswer(resp, statusOK)
	if err != nil {
		return nil, err
	}

	var sr protocol.ProxySessionResponse
	if err := json.Unmarshal(body, &sr); err != nil || sr.Session == "" {
		return nil, fmt.Errorf("the answer to the proxy session is not a session: %w", errRefusedShape)
	}

	return &proxySession{key: priv, id: sr.Session, assignment: sr.Assignment}, nil
}

// upstreamCredential reads the credential of the upstream proxy of the pool
// with the key of the proxy session. It returns false for a pool with no
// upstream proxy, which answers 404 with the code no-upstream.
func (c *OpenerClient) upstreamCredential(ctx context.Context, sess *proxySession) (
	*protocol.UpstreamCredentialResponse, bool, error,
) {
	resp, err := c.client.Signed(ctx, sess.key, sess.id, &session.Request{
		Method: methodPost, Path: protocol.PathProxyUpstreamCredential, Body: nil, Header: nil, NewConn: false,
	}, nil)
	if err != nil {
		return nil, false, fmt.Errorf("ask for the credential of the upstream proxy: %w", err)
	}

	if resp.Status == statusGone {
		var body protocol.Error
		if json.Unmarshal(resp.Body, &body) == nil && body.Code == protocol.ErrorNoUpstream {
			return nil, false, nil
		}
	}

	body, err := decodeAnswer(resp, statusOK)
	if err != nil {
		return nil, false, err
	}

	var cr protocol.UpstreamCredentialResponse
	if err := json.Unmarshal(body, &cr); err != nil {
		return nil, false, fmt.Errorf("the answer to the upstream credential is not a credential: %w", errRefusedShape)
	}

	return &cr, true, nil
}

// proxySession is the open proxy session of a claim: its key, its ID and its
// assignment.
type proxySession struct {
	key        ed25519.PrivateKey
	id         string
	assignment protocol.ProxyAssignment
}

// jsonContentType returns the content type of a JSON body.
func jsonContentType() map[string]string {
	return map[string]string{"Content-Type": "application/json"}
}

// decodeAnswer returns the body of resp when it has the status want, and an
// *OpenError for a refusal of the server. The text of an error holds the
// code of the protocol and no part of a body, so no credential and no token
// of a request or an answer reaches an error text.
func decodeAnswer(resp *session.Response, want int) ([]byte, error) {
	if resp.Status == want {
		return resp.Body, nil
	}

	var body protocol.Error
	if resp.Status >= statusBadReq && json.Unmarshal(resp.Body, &body) == nil && body.Code != "" {
		return nil, &OpenError{Code: body.Code}
	}

	// An answer with no protocol body is a refusal of a proxy or a load
	// balancer, or a broken server: it is not a code of the protocol, so the
	// coordinator reports it as unavailable.
	return nil, &OpenError{Code: protocol.ErrorUnavailable}
}
