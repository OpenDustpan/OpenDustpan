package run_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errMalformed is the error of a transport that cannot read an answer.
var errMalformed = errors.New("malformed answer")

// quoteTransport passes each call to next, but answers the calls to path with
// the result of quote.
type quoteTransport struct {
	next  session.Transport
	path  string
	quote func(body string) (*session.Response, error)
}

func (q quoteTransport) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	if req.Path == q.path {
		return q.quote(string(req.Body))
	}

	resp, err := q.next.Do(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("send to the next transport: %w", err)
	}

	return resp, nil
}

// TestTheLogHoldsNoTextOfARefusal checks each exit of the session exchange
// against a server that quotes the request in its message.
func TestTheLogHoldsNoTextOfARefusal(t *testing.T) {
	t.Parallel()

	for code, exit := range map[string]launcher.ExitCode{
		protocol.ErrorInvalid:            launcher.ExitHandoff,
		protocol.ErrorUnavailable:        launcher.ExitHandoff,
		protocol.ErrorClaimLost:          launcher.ExitClaimLost,
		protocol.ErrorVersionUnsupported: launcher.ExitVersion,
	} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()

			f := newFake()
			cfg := config(t, f)
			cfg.Client.Transport = quoteTransport{
				next: f, path: protocol.PathSession,
				quote: func(body string) (*session.Response, error) {
					return answer(400, &protocol.Error{Code: code, Message: "cannot read " + body, Supported: ""}), nil
				},
			}

			wantExit(t, cfg, exit)

			messages := cfg.messages.String()
			want := "the server answered 400 " + code

			if strings.Contains(messages, "cannot read") || !strings.Contains(messages, want) {
				t.Fatalf("the log must hold the status and the code, not the message of the server: %s", messages)
			}
		})
	}
}

// TestTheLogMasksEachToken checks the mask of the log alone. The session
// package removes no token from an error of the finish call.
func TestTheLogMasksEachToken(t *testing.T) {
	t.Parallel()

	gitToken := "fake-" + rand.Text()

	f := newFake(toolStep("true"))
	f.credentials = func(string) *session.Response {
		return answer(200, &protocol.CredentialsResponse{
			Token: stubBearer(), ExpiresAt: credentialExpiry(), Files: nil,
			Git: &protocol.GitCredential{
				Host: "git.example.com", Username: "x", Token: gitToken, ExpiresAt: credentialExpiry(),
			},
		})
	}

	cfg := config(t, f)
	cfg.Client.Transport = quoteTransport{
		next: f, path: protocol.PathSessionFinish,
		quote: func(string) (*session.Response, error) {
			return nil, fmt.Errorf("%w: %s %s %s", errMalformed, handoff, stubBearer(), gitToken)
		},
	}

	wantExit(t, cfg, launcher.ExitUnreported)

	messages := cfg.messages.String()
	for _, token := range []string{handoff, stubBearer(), gitToken} {
		if strings.Contains(messages, token) {
			t.Errorf("the log holds the token %s", token)
		}
	}

	if want := "malformed answer: [masked] [masked] [masked]"; !strings.Contains(messages, want) {
		t.Errorf("the log does not hold %q: %s", want, messages)
	}
}

// TestTheAuditHoldsNoTokenOfAnAnswer checks a server that gives the handoff
// token back as the job of the assignment. The audit of the caller gets a fixed
// text in place of it, whatever the caller does with its records.
func TestTheAuditHoldsNoTokenOfAnAnswer(t *testing.T) {
	t.Parallel()

	f := newFake(step("a", "true"))
	f.assignment.Job = handoff
	cfg := config(t, f)

	wantExit(t, cfg, launcher.ExitClaimLost)

	if len(cfg.audit.calls) != 1 || cfg.audit.calls[0].claim != "[not valid]" {
		t.Errorf("audit calls = %+v, want one with no name of the claim", cfg.audit.calls)
	}

	if strings.Contains(cfg.messages.String(), handoff) {
		t.Error("the log holds the handoff token")
	}
}
