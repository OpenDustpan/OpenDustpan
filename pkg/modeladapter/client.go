package modeladapter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/egress"
)

// Timeouts of the connection, below the call timeout.
const (
	dialTimeout         = 30 * time.Second
	tlsHandshakeTimeout = 30 * time.Second
	idleConnTimeout     = 90 * time.Second
	maxIdleConns        = 8

	maxErrorBodyBytes = 64 << 10
	maxRequestIDBytes = 128
)

// NewClient returns the HTTP client of an adapter. It checks each resolved
// address with guard when the connection opens, follows no redirect and uses
// no proxy.
//
// Defense in depth: CheckModelURL checks the URL when the document is saved
// and at use. These settings stay so that the client alone refuses a
// redirect to another host, a proxy from the environment and an address that
// the resolver answers at the dial.
func NewClient(guard egress.DialGuard) *http.Client {
	dialer := &net.Dialer{ //nolint:exhaustruct_v5 // The zero value of each other field is the default.
		Timeout: dialTimeout, Control: guard.Control,
	}

	return &http.Client{
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: tlsHandshakeTimeout,
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        maxIdleConns,
			IdleConnTimeout:     idleConnTimeout,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Endpoint is one call target: the settings of the connection and what a
// call needs. Each adapter holds one.
type Endpoint struct {
	Settings agent.ModelSettings
	// Path is added to the base URL, for example /chat/completions.
	Path string
	// Open reads the value of a secret item at the call.
	Open   func(context.Context, agent.SecretRef) ([]byte, error)
	Client *http.Client
	Clock  func() time.Time
	Log    *slog.Logger
	// HMACKey is the key of the installation. It makes the conversation key.
	HMACKey []byte
	// Accept is the Accept header of a call.
	Accept string
	// IdleTimeout replaces the package IdleTimeout when it is above 0. Tests
	// use it.
	IdleTimeout time.Duration
}

// Reply is the answer of a call with a 2xx status.
type Reply struct {
	Header    http.Header
	Body      io.ReadCloser
	RequestID string
}

// Do sends body to the endpoint and returns the reply of a 2xx status. A
// reply of another status ends in the error that MapError returns. Body of
// the reply reads at most MaxBodyBytes and fails when no byte arrives for the
// idle timeout. The error never holds the text of the request, of the answer
// or of a secret.
func (e *Endpoint) Do(ctx context.Context, conversation agent.RunID, body []byte) (*Reply, error) {
	callCtx, cancel := context.WithTimeout(ctx, CallTimeout)

	req, err := e.request(callCtx, conversation, body)
	if err != nil {
		cancel()

		return nil, err
	}

	resp, err := e.Client.Do(req)
	if err != nil {
		cancel()

		return nil, transportError(ctx, err)
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		defer cancel()

		defer Discard(resp.Body)

		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		if readErr != nil {
			data = nil // The status alone decides the result.
		}

		return nil, MapError(resp.StatusCode, resp.Header, data, e.Settings, e.Clock())
	}

	return &Reply{
		Header:    resp.Header,
		Body:      newLimitedBody(resp.Body, cancel, e.idle()),
		RequestID: e.requestID(resp.Header),
	}, nil
}

// ConversationKey returns the key to send for conversation, with the prefix
// of the document, or "" when the document names no place or the request has
// no conversation.
func (e *Endpoint) ConversationKey(conversation agent.RunID) string {
	s := e.Settings
	if conversation == "" || (len(s.KeyHeaders) == 0 && s.KeyBodyField == "") {
		return ""
	}

	return s.KeyPrefix + ConversationKey(e.HMACKey, conversation)
}

func (e *Endpoint) idle() time.Duration {
	if e.IdleTimeout > 0 {
		return e.IdleTimeout
	}

	return IdleTimeout
}

func (e *Endpoint) request(ctx context.Context, conversation agent.RunID, body []byte) (*http.Request, error) {
	s := e.Settings

	target, err := url.Parse(strings.TrimSuffix(s.BaseURL, "/") + e.Path)
	if err != nil {
		return nil, fmt.Errorf("%w: the base URL does not parse", agent.ErrModelRequest)
	}

	q := target.Query()

	for _, entry := range s.Query {
		v, valueErr := e.value(ctx, entry)
		if valueErr != nil {
			return nil, valueErr
		}

		q.Set(entry.Name, v)
	}

	target.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("%w: the request does not build", agent.ErrModelRequest)
	}

	if err := e.setHeaders(ctx, req, conversation); err != nil {
		return nil, err
	}

	return req, nil
}

func (e *Endpoint) setHeaders(ctx context.Context, req *http.Request, conversation agent.RunID) error {
	s := e.Settings

	ua := s.UserAgent
	if ua == "" {
		ua = DefaultUserAgent
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", e.Accept)
	req.Header.Set("User-Agent", ua)

	for _, entry := range s.Headers {
		v, err := e.value(ctx, entry)
		if err != nil {
			return err
		}

		req.Header.Set(entry.Name, v)
	}

	if !s.AuthNone && s.AuthSecret != "" {
		secret, err := e.Open(ctx, s.AuthSecret)
		if err != nil {
			return fmt.Errorf("%w: the credential could not be read", agent.ErrModelUnavailable)
		}

		v := s.AuthPrefix + string(secret)
		if !headerValueOK(v) {
			return fmt.Errorf("%w: the credential is not a valid header value", agent.ErrModelAuth)
		}

		req.Header.Set(s.AuthHeader, v)
	}

	if key := e.ConversationKey(conversation); key != "" {
		for _, h := range s.KeyHeaders {
			req.Header.Set(h, key)
		}
	}

	return nil
}

func (e *Endpoint) value(ctx context.Context, entry agent.SettingEntry) (string, error) {
	if entry.Secret == "" {
		return entry.Value, nil
	}

	secret, err := e.Open(ctx, entry.Secret)
	if err != nil {
		return "", fmt.Errorf("%w: a secret item could not be read", agent.ErrModelUnavailable)
	}

	if !headerValueOK(string(secret)) {
		return "", fmt.Errorf("%w: a secret item is not a valid header value", agent.ErrModelAuth)
	}

	return string(secret), nil
}

// requestID returns the first request ID header of the answer, if it passes
// the allowlist, or "". The provider sends it, so a value that fails is
// dropped and not fixed.
func (e *Endpoint) requestID(h http.Header) string {
	for _, name := range e.Settings.RequestIDHeaders {
		v := h.Get(name)
		if v == "" {
			continue
		}

		if len(v) <= maxRequestIDBytes && requestIDOK(v) {
			return v
		}

		return ""
	}

	return ""
}

// transportError maps an error of the client to a sentinel. The text of err
// can hold the URL, and the URL can hold a query value from a secret item,
// so the result holds a class only.
func transportError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("model call ended: %w", ctxErr)
	}

	if errors.Is(err, egress.ErrRefused) {
		return fmt.Errorf("%w: %w", agent.ErrModelRequest, egress.ErrRefused)
	}

	return fmt.Errorf("%w: the call failed", agent.ErrModelUnavailable)
}

// headerValueOK refuses a value that holds a control character, so a secret
// cannot split a header.
func headerValueOK(v string) bool {
	if !utf8.ValidString(v) {
		return false
	}

	for _, r := range v {
		if r < ' ' || r == 0x7f {
			return false
		}
	}

	return true
}

func requestIDOK(v string) bool {
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == ':':
		default:
			return false
		}
	}

	return true
}
