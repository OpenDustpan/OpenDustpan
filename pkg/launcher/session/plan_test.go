package session_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const planText = "the plan"

func planPart(kind, text string) protocol.PlanPart {
	sum := sha256.Sum256([]byte(text))

	return protocol.PlanPart{Kind: kind, Size: int64(len(text)), SHA256: hex.EncodeToString(sum[:]), Path: ""}
}

// TestPlanCalls checks the path, the body and the hash header of each plan
// call, and that a read asks for an answer of the size of the part.
func TestPlanCalls(t *testing.T) {
	t.Parallel()

	large := planPart("plan-display", planText)
	large.Size = protocol.MaxBody + 1

	f := newFake(t, opened(t, func(req *session.Request) (*session.Response, error) {
		if req.Method == http.MethodGet {
			return &session.Response{Status: 200, Body: []byte(planText), RetryAfter: 0}, nil
		}

		return noBody(), nil
	}))
	sess := open(t, f)
	want := planPart("plan-apply", planText)

	got, err := sess.PutPlanPart(t.Context(), "plan-apply", []byte(planText))
	if err != nil || got != want {
		t.Fatalf("PutPlanPart = %+v, %v; want %+v", got, err, want)
	}

	if err = sess.CommitPlan(t.Context(), []protocol.PlanPart{got}); err != nil {
		t.Fatalf("CommitPlan: %v", err)
	}

	content, err := sess.PlanPart(t.Context(), want)
	if err != nil || string(content) != planText {
		t.Fatalf("PlanPart = %q, %v", content, err)
	}

	if _, err = sess.PlanPart(t.Context(), large); !errors.Is(err, session.ErrPlanPart) {
		t.Fatalf("PlanPart of a short answer = %v, want ErrPlanPart", err)
	}

	checkCalls(t, f.calls, []string{
		protocol.PathSession, "/runner/v1/session/plan/uploads/plan-apply", protocol.PathSessionPlanCommit,
		"/runner/v1/session/plan/parts/plan-apply", "/runner/v1/session/plan/parts/plan-display",
	})

	checkUpload(t, f.calls[1], want)
	checkCommit(t, f.calls[2], want)

	if a, b := f.calls[3].AnswerLimit, f.calls[4].AnswerLimit; a != protocol.MaxBody || b != protocol.MaxBody+1 {
		t.Fatalf("answer limits = %d, %d; want %d and one more", a, b, protocol.MaxBody)
	}
}

// checkUpload checks that req sends planText with the hash of want.
func checkUpload(t *testing.T, req *session.Request, want protocol.PlanPart) {
	t.Helper()

	if req.Method != http.MethodPut || string(req.Body) != planText ||
		req.Header[protocol.HeaderContentSHA256] != want.SHA256 {
		t.Fatalf("upload = %+v, want the content with its hash", req)
	}
}

// checkCommit checks that req commits the part want only.
func checkCommit(t *testing.T, req *session.Request, want protocol.PlanPart) {
	t.Helper()

	var commit protocol.PlanCommit

	err := json.Unmarshal(req.Body, &commit)
	if err != nil || !slices.Equal(commit.Parts, []protocol.PlanPart{want}) {
		t.Fatalf("commit = %s, %v", req.Body, err)
	}
}

// TestPlanCallsRefuseHostileValues checks that no call starts for a kind, a
// size or a hash that is not valid.
func TestPlanCallsRefuseHostileValues(t *testing.T) {
	t.Parallel()

	f := newFake(t, opened(t, func(*session.Request) (*session.Response, error) { return noBody(), nil }))
	sess := open(t, f)

	for _, kind := range []string{"", "log", "../finish", "plan-apply\n", "Plan-Apply", "plan-apply/../commit"} {
		if _, err := sess.PutPlanPart(t.Context(), kind, nil); !errors.Is(err, session.ErrInvalid) {
			t.Errorf("PutPlanPart(%q) = %v, want ErrInvalid", kind, err)
		}

		if _, err := sess.PlanPart(t.Context(), planPart(kind, "x")); !errors.Is(err, session.ErrInvalid) {
			t.Errorf("PlanPart(%q) = %v, want ErrInvalid", kind, err)
		}
	}

	for name, change := range map[string]func(p *protocol.PlanPart){
		"a negative size":          func(p *protocol.PlanPart) { p.Size = -1 },
		"a size that is too large": func(p *protocol.PlanPart) { p.Size = job.MaxPlanPart + 1 },
		"a hash that is not valid": func(p *protocol.PlanPart) { p.SHA256 = "abcd" },
	} {
		p := planPart("plan-apply", "x")
		change(&p)

		if _, err := sess.PlanPart(t.Context(), p); !errors.Is(err, session.ErrInvalid) {
			t.Errorf("PlanPart with %s = %v, want ErrInvalid", name, err)
		}
	}

	if _, err := sess.PutPlanPart(t.Context(), "plan-apply", make([]byte, job.MaxPlanPart+1)); !errors.Is(err,
		session.ErrInvalid) {
		t.Errorf("PutPlanPart above the limit = %v, want ErrInvalid", err)
	}

	if len(f.calls) != 1 {
		t.Fatalf("calls = %d, want the exchange only", len(f.calls))
	}
}

// TestPlanPartReturnsOnlyTheNamedContent checks that an answer with another
// size or another hash gives no content.
func TestPlanPartReturnsOnlyTheNamedContent(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"other content": "the plaN", "short content": "the pla", "long content": planText + "x", "no content": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFake(t, opened(t, func(*session.Request) (*session.Response, error) {
				return &session.Response{Status: 200, Body: []byte(body), RetryAfter: 0}, nil
			}))

			got, err := open(t, f).PlanPart(t.Context(), planPart("plan-apply", planText))
			if !errors.Is(err, session.ErrPlanPart) || got != nil {
				t.Fatalf("PlanPart = %q, %v; want ErrPlanPart and no content", got, err)
			}
		})
	}
}

// TestPlanCallsReportTheAnswer checks that no plan call takes a refusal as
// success.
func TestPlanCallsReportTheAnswer(t *testing.T) {
	t.Parallel()

	f := newFake(t, opened(t, func(*session.Request) (*session.Response, error) {
		return errorAnswer(t, 409, protocol.ErrorPlanStale), nil
	}))
	sess := open(t, f)

	_, putErr := sess.PutPlanPart(t.Context(), "plan-apply", nil)
	_, getErr := sess.PlanPart(t.Context(), planPart("plan-apply", ""))

	for name, err := range map[string]error{
		"PutPlanPart": putErr, "PlanPart": getErr, "CommitPlan": sess.CommitPlan(t.Context(), nil),
	} {
		if !errors.Is(err, session.ErrPlanStale) || errors.Is(err, session.ErrClaimLost) {
			t.Errorf("%s = %v, want ErrPlanStale", name, err)
		}
	}
}
