package run_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errMalformed is the error of a transport that cannot read an answer.
var errMalformed = errors.New("malformed answer")

// brokenSafeError is an error of a transport that breaks the rule of
// session.SafeError: its safe text holds tokens.
type brokenSafeError struct{ error }

func (e brokenSafeError) SafeText() string { return e.Error() }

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
			Withheld: nil,
			Token:    stubBearer(), ExpiresAt: credentialExpiry(), Files: nil,
			Variables: nil, Values: nil, Secrets: nil, Profiles: nil,
			Git: &protocol.GitCredential{
				Host:       "git.example.com",
				Repository: "acme/infra",
				Username:   "x",
				Token:      gitToken,
				ExpiresAt:  credentialExpiry(),
			},
		})
	}

	cfg := config(t, f)
	cfg.Client.Transport = quoteTransport{
		next: f, path: protocol.PathSessionFinish,
		quote: func(string) (*session.Response, error) {
			return nil, brokenSafeError{fmt.Errorf("%w: %s %s %s", errMalformed, handoff, stubBearer(), gitToken)}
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

// TestTheLogMasksTheCredentialsFileOfPulumi checks the mask against the content of
// the file that a tool step of Pulumi gets: its JSON holds the job token two times.
//
// Guard under test: addCredentials in askCredentials, which runs before the
// launcher makes the file.
func TestTheLogMasksTheCredentialsFileOfPulumi(t *testing.T) {
	t.Parallel()

	const server = "https://dustpan.example"

	jobToken := "fake-" + rand.Text()

	content, err := launcher.PulumiCredentials(server, jobToken)
	if err != nil {
		t.Fatal(err)
	}

	f := newFake(toolStep(`test -s "$PULUMI_HOME/credentials.json"`))
	f.assignment.Tool, f.assignment.ServerURL = string(launcher.ToolPulumi), server
	f.credentials = func(string) *session.Response {
		return answer(200, &protocol.CredentialsResponse{
			Withheld: nil,
			Token:    jobToken, ExpiresAt: credentialExpiry(), Files: nil, Git: nil,
			Variables: nil, Values: nil, Secrets: nil, Profiles: nil,
		})
	}

	var finish string

	cfg := config(t, f)
	cfg.Client.Transport = quoteTransport{
		next: f, path: protocol.PathSessionFinish,
		quote: func(body string) (*session.Response, error) {
			finish = body

			return nil, brokenSafeError{fmt.Errorf("%w: %s", errMalformed, content)}
		},
	}

	wantExit(t, cfg, launcher.ExitUnreported)

	if !strings.Contains(finish, `"succeeded":true`) {
		t.Errorf("the step did not find its credentials file: %s", finish)
	}

	messages := cfg.messages.String()
	if strings.Contains(messages, jobToken) || !strings.Contains(messages, launcher.MaskText) {
		t.Errorf("the log holds the job token or no mask: %s", messages)
	}
}

// TestAShortTokenIsRefused checks a token that the log cannot mask. No step
// starts, and the text names the token and not its value.
func TestAShortTokenIsRefused(t *testing.T) {
	t.Parallel()

	const short = "dph_0123456789a"

	started := func(t *testing.T, f *fakeServer, cfg runConfig, exit launcher.ExitCode, want string) {
		t.Helper()

		marker := filepath.Join(t.TempDir(), "started")
		f.assignment.Steps[0].Args = []string{"touch", marker}

		wantExit(t, cfg, exit)

		if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the step started: %v", err)
		}

		if got := cfg.messages.String(); strings.Contains(got, short) || !strings.Contains(got, want) {
			t.Errorf("the log holds the token or no %q: %s", want, got)
		}
	}

	t.Run("handoff token", func(t *testing.T) {
		t.Parallel()

		f := newFake(toolStep("true"))
		cfg := config(t, f)
		cfg.Handoff = short

		started(t, f, cfg, launcher.ExitHandoff, "the token has fewer than 16 characters, so the log cannot mask it")
	})

	for name, creds := range map[string]protocol.CredentialsResponse{
		"job token": {
			Withheld: nil,
			Token:    short, ExpiresAt: credentialExpiry(), Files: nil, Git: nil,
			Variables: nil, Values: nil, Secrets: nil, Profiles: nil,
		},
		"git token": {
			Withheld: nil,
			Token:    stubBearer(), ExpiresAt: credentialExpiry(), Files: nil,
			Variables: nil, Values: nil, Secrets: nil, Profiles: nil,
			Git: &protocol.GitCredential{
				Host: "git.example.com", Repository: "acme/infra", Username: "x", Token: short, ExpiresAt: credentialExpiry(),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFake(toolStep("true"))
			f.credentials = func(string) *session.Response { return answer(200, &creds) }

			started(t, f, config(t, f), launcher.ExitOK,
				"the "+name+" is not valid: the token has fewer than 16 characters, so the log cannot mask it")
		})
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
