package session_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// failingStream is a StreamTransport whose streams fail with err.
type failingStream struct {
	session.Transport

	resp *session.Response
	err  error
}

func (f failingStream) Stream(context.Context, *session.StreamRequest) (*session.Response, error) {
	return f.resp, f.err
}

// TestPlanPartErrorsQuoteNoAnswer checks the upload and the read of a plan part
// against a transport whose error quotes an answer that it could not read.
//
// Guard under test: failedCall in the stream of a session.
func TestPlanPartErrorsQuoteNoAnswer(t *testing.T) {
	t.Parallel()

	cause := quotedError{handoff}
	opening := newFake(t, opened(t, func(*session.Request) (*session.Response, error) { return nil, cause }))

	s, err := session.Open(t.Context(), &session.Client{
		Server: server, Transport: failingStream{Transport: opening, resp: nil, err: cause}, Release: release, Now: nil,
		StepUser: nil,
	}, handoff)
	if err != nil {
		t.Fatal(err)
	}

	part := protocol.PlanPart{Kind: "plan-apply", Size: 1, SHA256: strings.Repeat("ab", 32)}

	for name, got := range map[string]error{
		"upload": s.PutPlanPart(t.Context(), part, strings.NewReader("x")),
		"read":   s.GetPlanPart(t.Context(), part.Kind, 1, io.Discard),
	} {
		if !errors.Is(got, session.ErrUnavailable) || !errors.Is(got, cause) {
			t.Errorf("%s = %v, want ErrUnavailable with its cause", name, got)

			continue
		}

		if strings.Contains(got.Error(), handoff) || !strings.Contains(got.Error(), "/runner/v1/session/plan/") {
			t.Errorf("%s: the error is %q, want the path of the call and no text of the answer", name, got)
		}
	}
}
