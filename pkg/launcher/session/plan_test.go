package session_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// streamServer is a fakeServer that also streams. It checks the proof of each
// stream as the server does.
type streamServer struct {
	*fakeServer

	got  *session.StreamRequest
	body string
	resp *session.Response
}

func (s *streamServer) Stream(ctx context.Context, req *session.StreamRequest) (*session.Response, error) {
	s.got = req

	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err //nolint:wrapcheck // A fake transport gives the error of the body.
		}

		s.body = string(b)
	} else {
		s.body = ""
	}

	signed := req.Request
	signed.Body = []byte(s.body)

	return s.Do(ctx, &signed)
}

// planSession opens a session on a streamServer that answers each stream with
// resp.
func planSession(t *testing.T, resp *session.Response) (*session.Session, *streamServer) {
	t.Helper()

	srv := &streamServer{fakeServer: nil, got: nil, body: "", resp: resp}
	srv.fakeServer = newFake(t, opened(t, func(*session.Request) (*session.Response, error) { return srv.resp, nil }))

	s, err := session.Open(t.Context(), &session.Client{
		Server: server, Transport: srv, Release: release, Now: nil, StepUser: nil,
	}, handoff)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	return s, srv
}

// TestPlanPartCallsRefuseHostileValues checks that a kind or a hash that is not
// valid sends no request: neither can change the path or the header of a call.
func TestPlanPartCallsRefuseHostileValues(t *testing.T) {
	t.Parallel()

	good := strings.Repeat("ab", 32)
	s, srv := planSession(t, nil)

	for _, p := range []protocol.PlanPart{
		{Kind: "../finish", Size: 1, SHA256: good},
		{Kind: "", Size: 1, SHA256: good},
		{Kind: "plan-apply\n", Size: 1, SHA256: good},
		{Kind: "plan-apply", Size: 1, SHA256: "ab"},
		{Kind: "plan-apply", Size: 1, SHA256: strings.ToUpper(good)},
	} {
		if err := s.PutPlanPart(t.Context(), p, strings.NewReader("x")); !errors.Is(err, session.ErrInvalid) {
			t.Errorf("PutPlanPart(%+v) = %v, want ErrInvalid", p, err)
		}
	}

	if err := s.GetPlanPart(t.Context(), "../finish", 1, io.Discard); !errors.Is(err, session.ErrInvalid) {
		t.Errorf("GetPlanPart = %v, want ErrInvalid", err)
	}

	if srv.got != nil {
		t.Fatalf("the session sent %+v", srv.got)
	}
}

// TestPlanPartCallsAreSigned checks the path, the size and the signed hash of an
// upload, and the limit of a read.
func TestPlanPartCallsAreSigned(t *testing.T) {
	t.Parallel()

	h := sha256.Sum256([]byte("plan"))
	sum := hex.EncodeToString(h[:])
	s, srv := planSession(t, &session.Response{Status: 204, Body: nil, RetryAfter: 0})

	err := s.PutPlanPart(t.Context(), protocol.PlanPart{Kind: "plan-apply", Size: 4, SHA256: sum},
		strings.NewReader("plan"))
	if err != nil || srv.body != "plan" || srv.got.Size != 4 ||
		srv.got.Request.Path != "/runner/v1/session/plan/uploads/plan-apply" ||
		srv.got.Request.Header[protocol.HeaderContentSHA256] != sum {
		t.Fatalf("upload = %+v, %v", srv.got, err)
	}

	srv.resp = &session.Response{Status: 200, Body: nil, RetryAfter: 0}

	if err = s.GetPlanPart(t.Context(), "plan-apply", 7, io.Discard); err != nil || srv.got.SinkMax != 7 ||
		srv.got.Request.Path != "/runner/v1/session/plan/parts/plan-apply" {
		t.Fatalf("read = %+v, %v", srv.got, err)
	}
}

// TestPlanAnswersKeepTheirSentinel checks the error of each refusal of a plan
// call.
func TestPlanAnswersKeepTheirSentinel(t *testing.T) {
	t.Parallel()

	for code, want := range map[string]error{
		protocol.ErrorPlanStale: session.ErrPlanStale,
		protocol.ErrorClaimLost: session.ErrClaimLost,
		protocol.ErrorConflict:  session.ErrRefused,
	} {
		s, _ := planSession(t, errorAnswer(t, 409, code))

		if err := s.CommitPlan(t.Context(), nil); !errors.Is(err, want) {
			t.Errorf("CommitPlan with %s = %v, want %v", code, err, want)
		}
	}
}
