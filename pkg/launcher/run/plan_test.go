package run_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	planText = "plan file of the plan phase"
	planPath = "tfplan"
	planKind = "plan-apply"
)

// commitPlan stores a commit. The caller holds the lock.
func (f *fakeServer) commitPlan(req *session.Request) *session.Response {
	if f.commitAnswer != nil {
		return f.commitAnswer
	}

	var c protocol.PlanCommit
	if !decode(req.Body, &c) {
		return refusal(400, protocol.ErrorInvalid)
	}

	for _, p := range c.Parts {
		if text, ok := f.planParts[p.Kind]; !ok || sum(text) != p.SHA256 || int64(len(text)) != p.Size {
			return refusal(409, protocol.ErrorConflict)
		}
	}

	f.commits = append(f.commits, c)

	return noBody()
}

// Stream implements session.StreamTransport for the parts of a plan.
func (f *fakeServer) Stream(_ context.Context, req *session.StreamRequest) (*session.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.streams++

	if f.streamAnswer != nil {
		return f.streamAnswer(f.streams, req)
	}

	return f.servePart(req)
}

// servePart stores or sends a part of a plan. The caller holds the lock.
func (f *fakeServer) servePart(req *session.StreamRequest) (*session.Response, error) {
	if step, ok := strings.CutPrefix(req.Request.Path, "/runner/v1/session/unstored-state/"); ok {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("body: %w", err)
		}

		if int64(len(body)) != req.Size ||
			sum(string(body)) != req.Request.Header[protocol.HeaderContentSHA256] {
			return refusal(401, protocol.ErrorBadProof), nil
		}

		f.unstored[step] = string(body)

		return noBody(), nil
	}

	if kind, ok := strings.CutPrefix(req.Request.Path, "/runner/v1/session/plan/uploads/"); ok {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("body: %w", err)
		}

		if int64(len(body)) != req.Size ||
			sum(string(body)) != req.Request.Header[protocol.HeaderContentSHA256] {
			return refusal(401, protocol.ErrorBadProof), nil
		}

		f.planParts[kind] = string(body)

		return noBody(), nil
	}

	kind, _ := strings.CutPrefix(req.Request.Path, "/runner/v1/session/plan/parts/")

	text, ok := f.planParts[kind]
	if !ok {
		return refusal(404, protocol.ErrorNotFound), nil
	}

	if _, err := io.Copy(req.Sink, strings.NewReader(text)); err != nil {
		return nil, fmt.Errorf("sink: %w", err)
	}

	return &session.Response{Status: 200, Body: nil, RetryAfter: 0}, nil
}

// planStep returns a step that runs script in a shell and declares outputs.
func planStep(name, script string, outputs ...protocol.Output) protocol.Step {
	s := step(name, "sh", "-c", script)
	s.Outputs = outputs

	return s
}

// output returns an output that a later phase needs.
func output(kind, path string) protocol.Output {
	return protocol.Output{Kind: kind, Path: path, Args: nil, StandardOutput: false, Needed: true}
}

// applyFake returns the server side of an apply phase that applies planText to the
// code of giveCode.
func applyFake(tb testing.TB, steps ...protocol.Step) *fakeServer {
	tb.Helper()

	f := newFake(steps...)
	giveCode(tb, f)
	givePlan(f)

	return f
}

// givePlan makes the phase of f an apply phase that applies planText.
func givePlan(f *fakeServer) {
	f.assignment.Phase = "apply"
	f.assignment.Plan = &protocol.Plan{
		ID:        "pln-1",
		Parts:     []protocol.PlanPart{{Kind: planKind, Size: int64(len(planText)), SHA256: sum(planText)}},
		ApplyPath: planPath,
	}
	f.planParts[planKind] = planText
}

// wantFailed checks that the phase failed with a message that holds text.
func wantFailed(t *testing.T, f *fakeServer, text string) {
	t.Helper()

	if f.finish == nil || f.finish.Succeeded || !strings.Contains(f.finish.Message, text) {
		t.Fatalf("finish = %+v, want a failed phase with %q", f.finish, text)
	}
}

// TestPlanPhaseStoresItsPlan checks that the launcher uploads each output after
// the last step that declares one and commits them in one call, before that step
// ends, and that the log of the step names each part and its hash.
func TestPlanPhaseStoresItsPlan(t *testing.T) {
	t.Parallel()

	f := newFake(
		planStep("plan", "printf %s '"+planText+"' > tfplan", output(planKind, planPath)),
		planStep(
			"show",
			"mkdir -p out && printf {} > real.json && ln -s ../real.json out/plan.json",
			output("plan-display", "out/plan.json"),
		),
		step("after", "true"),
	)
	wantExit(t, config(t, f), launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded {
		t.Fatalf("finish = %+v, want success", f.finish)
	}

	if f.planParts[planKind] != planText || f.planParts["plan-display"] != "{}" || len(f.commits) != 1 ||
		len(f.commits[0].Parts) != 2 {
		t.Fatalf("parts = %q, commits = %+v, want both parts in one commit", f.planParts, f.commits)
	}

	log := f.log("show")
	if !strings.Contains(log, sum(planText)) ||
		!strings.Contains(log, "the server stored the plan") {
		t.Fatalf("log of show = %q, want the hash of the plan and its commit", log)
	}

	if log := f.log("plan"); log != "" {
		t.Fatalf("log of plan = %q, want no upload before the last output", log)
	}
}

// TestPlanPhaseFailsWithoutAStoredPlan is the table of a plan phase whose plan
// the server does not store: the phase fails and no later step starts.
func TestPlanPhaseFailsWithoutAStoredPlan(t *testing.T) {
	t.Parallel()

	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("content outside"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	write := "printf %s '" + planText + "' > tfplan"

	cases := []struct {
		name, script string
		path         string
		change       func(f *fakeServer)
		want         string
	}{
		{"no file", "true", planPath, nil, `the phase left no output "plan-apply" at "tfplan"`},
		{"a link out of the checkout", "ln -s " + secret + " tfplan", planPath, nil, "the plan file is not usable"},
		{
			"a directory link out of the checkout", "ln -s " + filepath.Dir(secret) + " out", "out/secret", nil,
			"the plan file is not usable",
		},
		{"a directory", "mkdir tfplan", planPath, nil, "the plan file is not usable"},
		{"a pipe", "mkfifo tfplan", planPath, nil, "the plan file is not usable"},
		{"a file above the limit", "truncate -s 268435457 tfplan", planPath, nil, "has more than 268435456 bytes"},
		{"an upload that the server refuses", write, planPath, func(f *fakeServer) {
			f.streamAnswer = func(int, *session.StreamRequest) (*session.Response, error) {
				return refusal(401, protocol.ErrorBadProof), nil
			}
		}, "the server did not accept the call"},
		{"a server that never answers", write, planPath, func(f *fakeServer) {
			f.streamAnswer = func(int, *session.StreamRequest) (*session.Response, error) {
				return nil, errors.ErrUnsupported
			}
		}, "the call to the server failed"},
		{"a proxy that answers for the server", write, planPath, func(f *fakeServer) {
			f.streamAnswer = func(int, *session.StreamRequest) (*session.Response, error) {
				return &session.Response{Status: 502, Body: nil, RetryAfter: 0}, nil
			}
		}, "the call to the server failed"},
		{"a commit that the server refuses", write, planPath, func(f *fakeServer) {
			f.commitAnswer = refusal(409, protocol.ErrorConflict)
		}, "the server did not accept the call"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(planStep("plan", tc.script, output(planKind, tc.path)), step("after", "true"))
			if tc.change != nil {
				tc.change(f)
			}

			wantExit(t, config(t, f), launcher.ExitOK)
			wantFailed(t, f, tc.want)
			wantNoPlan(t, f, tc.want)
		})
	}
}

// wantNoPlan checks that the server stored no plan, that no later step began,
// and that the log of the plan step holds the reason.
func wantNoPlan(t *testing.T, f *fakeServer, reason string) {
	t.Helper()

	if len(f.commits) != 0 || len(f.begun) != 1 || !strings.Contains(f.log("plan"), reason) {
		t.Fatalf("commits = %v, begun = %v, log = %q; want no plan, one step and the reason",
			f.commits, f.begun, f.log("plan"))
	}

	for kind, text := range f.planParts {
		if strings.Contains(text, "outside") {
			t.Fatalf("the part %s holds a file outside the checkout", kind)
		}
	}
}

// TestAFailedPlanStepStoresNoPlan checks that a plan step that failed uploads
// nothing, also when it left a file.
func TestAFailedPlanStepStoresNoPlan(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("plan", "echo x > tfplan; exit 3", output(planKind, planPath)))
	wantExit(t, config(t, f), launcher.ExitOK)
	wantFailed(t, f, "exit code 3")

	if f.streams != 0 || len(f.commits) != 0 {
		t.Fatalf("streams = %d, commits = %v, want none", f.streams, f.commits)
	}
}

// TestPlanUploadIsTriedAgain checks that an upload with no answer goes again
// with the complete content.
func TestPlanUploadIsTriedAgain(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("plan", "printf %s '"+planText+"' > tfplan", output(planKind, planPath)))
	f.streamAnswer = func(n int, req *session.StreamRequest) (*session.Response, error) {
		if n > 1 {
			return f.servePart(req)
		}

		if _, err := io.CopyN(io.Discard, req.Body, 5); err != nil {
			return nil, fmt.Errorf("body: %w", err)
		}

		return nil, io.ErrUnexpectedEOF
	}

	wantExit(t, config(t, f), launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded || f.planParts[planKind] != planText || len(f.commits) != 1 {
		t.Fatalf("finish = %+v, parts = %q, want the complete plan", f.finish, f.planParts)
	}
}

// TestALostClaimEndsThePlanUpload checks that the launcher reports nothing more
// when the server answers an upload with a lost claim.
func TestALostClaimEndsThePlanUpload(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("plan", "echo x > tfplan", output(planKind, planPath)))
	f.streamAnswer = func(int, *session.StreamRequest) (*session.Response, error) {
		return refusal(409, protocol.ErrorClaimLost), nil
	}

	wantExit(t, config(t, f), launcher.ExitClaimLost)

	if f.finishes != 0 || len(f.commits) != 0 {
		t.Fatalf("finishes = %d, commits = %v, want none", f.finishes, f.commits)
	}
}

// TestAStalePlanEndsThePhase checks that the launcher reports nothing more when
// the server stored no plan because the state changed: the server ended the
// phase with that answer.
func TestAStalePlanEndsThePhase(t *testing.T) {
	t.Parallel()

	// A step that changes resources gives a late result after a lost claim. The
	// phase that the server ended gives none.
	f := newFake(changing(planStep("plan", "echo x > tfplan", output(planKind, planPath))), step("after", "true"))
	f.commitAnswer = refusal(409, protocol.ErrorPlanStale)

	wantExit(t, config(t, f), launcher.ExitClaimLost)

	if f.finishes != 0 || len(f.begun) != 1 {
		t.Fatalf("finishes = %d, begun = %v, want no finish and no later step", f.finishes, f.begun)
	}
}

// TestACancelEndsThePlanUpload checks that a cancel ends an upload that waits
// for an answer.
func TestACancelEndsThePlanUpload(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("plan", "echo x > tfplan", output(planKind, planPath)))
	cfg := config(t, f)
	started := make(chan struct{})
	cfg.Client.Transport = &stuckStream{fakeServer: f, started: started}
	f.renew = func(int) *session.Response {
		select {
		case <-started:
			return answer(
				200,
				&protocol.RenewResponse{
					ExpiresAt:   time.Time{},
					Lease:       protocol.FromStd(time.Minute),
					Canceled:    true,
					SessionOpen: false,
				},
			)
		default:
			return nil
		}
	}

	wantExit(t, cfg, launcher.ExitOK)
	wantFailed(t, f, "the job was canceled")
}

// TestAStopEndsTheWaitForAPlanCall checks the reason of a stop signal that comes
// while the launcher waits to try the upload again.
func TestAStopEndsTheWaitForAPlanCall(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("plan", "echo x > tfplan", output(planKind, planPath)))
	stop, waits := make(chan struct{}), make(chan struct{})

	cfg := config(t, f)
	cfg.Stop = stop
	cfg.Client.Transport = &awayStream{fakeServer: f}
	cfg.Sleep = func(ctx context.Context, _ time.Duration) bool {
		close(waits)
		<-ctx.Done()

		return false
	}

	go func() {
		<-waits
		close(stop)
	}()

	wantExit(t, cfg, launcher.ExitOK)
	wantFailed(t, f, "the launcher got a stop signal")
}

var errAway = errors.New("the server is away")

// awayStream is a fakeServer that is away for each stream.
type awayStream struct{ *fakeServer }

func (s *awayStream) Stream(context.Context, *session.StreamRequest) (*session.Response, error) {
	return nil, errAway
}

// stuckStream is a fakeServer whose streams wait for the end of their context.
type stuckStream struct {
	*fakeServer

	started chan struct{}
}

func (s *stuckStream) Stream(ctx context.Context, _ *session.StreamRequest) (*session.Response, error) {
	close(s.started)
	<-ctx.Done()

	return refusal(503, protocol.ErrorUnavailable), ctx.Err()
}

// lateStream is a fakeServer whose streams give their complete answer after the
// end of their context.
type lateStream struct {
	*fakeServer

	started chan struct{}
}

func (s *lateStream) Stream(ctx context.Context, req *session.StreamRequest) (*session.Response, error) {
	close(s.started)
	<-ctx.Done()

	return s.fakeServer.Stream(ctx, req)
}

// TestNoApplyAfterTheClaimEnds checks that the apply step does not start when
// the claim is lost or a cancel comes while the launcher reads the plan, also
// when the read ends with success.
func TestNoApplyAfterTheClaimEnds(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		answer *session.Response
		exit   launcher.ExitCode
	}{
		{"lost claim", refusal(409, protocol.ErrorClaimLost), launcher.ExitClaimLost},
		{
			"cancel",
			answer(
				200,
				&protocol.RenewResponse{
					ExpiresAt:   time.Time{},
					Lease:       protocol.FromStd(time.Minute),
					Canceled:    true,
					SessionOpen: false,
				},
			),
			launcher.ExitOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			marker := filepath.Join(t.TempDir(), "applied")
			f := applyFake(t, step("apply", "touch", marker))
			cfg := config(t, f)
			started := make(chan struct{})
			cfg.Client.Transport = &lateStream{fakeServer: f, started: started}
			f.renew = func(int) *session.Response {
				select {
				case <-started:
					return tc.answer
				default:
					return nil
				}
			}

			wantExit(t, cfg, tc.exit)

			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the apply step started after the end of the claim")
			}
		})
	}
}

// TestALostClaimEndsARunningApply checks that the launcher ends the apply step
// when the claim is lost while the step runs, and reports nothing more.
func TestALostClaimEndsARunningApply(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "applied")
	f := applyFake(
		t,
		step("apply", "sh", "-c", "echo applying; sleep 60; touch "+marker),
		step("after", "touch", marker),
	)
	f.renew = func(int) *session.Response {
		// The fake holds its lock in the call of this hook.
		if !strings.Contains(string(bytes.Join(f.logs["apply"], nil)), "applying") {
			return nil
		}

		return refusal(409, protocol.ErrorClaimLost)
	}

	wantExit(t, config(t, f), launcher.ExitClaimLost)

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the apply ran to its end after the claim was lost")
	}

	if f.finishes != 0 || len(f.ends) != 0 {
		t.Fatalf("finishes = %d, ends = %v, want no report", f.finishes, f.ends)
	}
}

// TestApplyPhaseGetsTheStoredPlan checks that each step of an apply phase finds
// exactly the plan of the plan phase, with mode 0600, and that the launcher reads
// it one time.
func TestApplyPhaseGetsTheStoredPlan(t *testing.T) {
	t.Parallel()

	f := applyFake(t, step("apply-init", "true"), step("apply", "sh", "-c", "stat -c %a tfplan; cat tfplan"))
	wantExit(t, config(t, f), launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded || f.streams != 1 {
		t.Fatalf("finish = %+v, streams = %d, want success and one read", f.finish, f.streams)
	}

	if got := f.log("apply"); got != "600\n"+planText {
		t.Fatalf("log of apply = %q, want mode 600 and the plan", got)
	}

	log := f.log("apply-init")
	if !strings.Contains(log, "wrote the plan pln-1 to") ||
		!strings.Contains(log, sum(planText)) {
		t.Fatalf("log of apply-init = %q, want the ID and the hash of the plan", log)
	}
}

// TestApplyPhaseRefusesAnotherPlan is the hostile table of the plan of an apply
// phase: no step starts, the phase fails, and the refusal has an audit record.
func TestApplyPhaseRefusesAnotherPlan(t *testing.T) {
	t.Parallel()

	sameSize := strings.Repeat("x", len(planText))

	cases := []struct {
		name   string
		change func(t *testing.T, f *fakeServer)
		want   string
	}{
		{"another content of the same size", func(_ *testing.T, f *fakeServer) {
			f.planParts[planKind] = sameSize
		}, "another SHA-256"},
		{"a shorter content", func(_ *testing.T, f *fakeServer) {
			f.planParts[planKind] = planText[:5]
		}, "another SHA-256"},
		{"no part on the server", func(_ *testing.T, f *fakeServer) {
			delete(f.planParts, planKind)
		}, "the server did not accept the call"},
		{"a file of the code at the path", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.ApplyPath = "main.tf"
		}, `the file "main.tf" is not the plan of the plan phase`},
		{"a file of the code behind a link of the code", func(_ *testing.T, f *fakeServer) {
			f.assignment.Source.Directory = ""
			f.assignment.Plan.ApplyPath = "live/main.tf"
		}, `the file "live/main.tf" is not the plan of the plan phase`},
		{"a link of the code to nowhere at the path", func(_ *testing.T, f *fakeServer) {
			f.assignment.Source.Directory = ""
			f.assignment.Plan.ApplyPath = "nowhere"
		}, "the plan file is not usable"},
		{"a directory of the code at the path", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.ApplyPath = "net"
		}, "the plan file is not usable"},
		{"a directory that the code does not have", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.ApplyPath = "out/tfplan"
		}, "the plan file is not usable"},
		{"a pipe of a step at the path", func(_ *testing.T, f *fakeServer) {
			before(f, "rm tfplan && mkfifo tfplan")
		}, "the plan file is not usable"},
		{"a link of a step out of the checkout", func(t *testing.T, f *fakeServer) {
			t.Helper()

			// The directory outside has the right plan, so only the place is wrong.
			outside := t.TempDir()
			before(f, "cp net/tfplan "+outside+" && mv net old && ln -s "+outside+" net")
			f.assignment.Plan.ApplyPath = "net/tfplan"
		}, "the plan file is not usable"},
		{"no path", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.ApplyPath = ""
		}, "no valid path"},
		{"a path out of the checkout", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.ApplyPath = "../tfplan"
		}, "no valid path"},
		{"an absolute path", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.ApplyPath = "/etc/passwd"
		}, "no valid path"},
		{"no part plan-apply", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.Parts[0].Kind = "plan-display"
		}, "0 parts plan-apply"},
		{"two parts plan-apply", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.Parts = append(f.assignment.Plan.Parts, f.assignment.Plan.Parts[0])
		}, "2 parts plan-apply"},
		{"a hash that is not valid", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.Parts[0].SHA256 = "abc"
		}, "the size or the SHA-256"},
		{"a size above the limit", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.Parts[0].Size = job.MaxPlanPart + 1
		}, "the size or the SHA-256"},
		{"a negative size", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.Parts[0].Size = -1
		}, "the size or the SHA-256"},
		{"an ID with a line feed", func(_ *testing.T, f *fakeServer) {
			f.assignment.Plan.ID = "pln-1\nforged"
		}, "the ID of the plan"},
		{"a plan for a plan phase", func(_ *testing.T, f *fakeServer) {
			f.assignment.Phase = "plan"
		}, "not an apply phase"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			marker := filepath.Join(t.TempDir(), "started")
			f := applyFake(t, step("apply", "touch", marker))
			tc.change(t, f)

			cfg := config(t, f)
			wantExit(t, cfg, launcher.ExitOK)
			wantFailed(t, f, tc.want)

			wantRefusedPlan(t, cfg, marker, tc.want)

			if strings.Contains(cfg.messages.String(), sameSize) {
				t.Fatal("the messages of the launcher hold the content of a plan")
			}
		})
	}
}

// before adds a step with script before the steps of f.
func before(f *fakeServer, script string) {
	f.assignment.Steps = slices.Insert(f.assignment.Steps, 0, step("before", "sh", "-c", script))
}

// wantRefusedPlan checks that the step that writes marker did not start, and that
// one refusal with the reason has an audit record.
func wantRefusedPlan(t *testing.T, cfg runConfig, marker, reason string) {
	t.Helper()

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the step started without the plan of the plan phase")
	}

	if len(cfg.audit.calls) != 1 || !strings.Contains(cfg.audit.calls[0].reason, reason) {
		t.Fatalf("audit = %+v, want one refusal with %q", cfg.audit.calls, reason)
	}
}

// TestPlanInTheCodeDirectory checks that the path of an output is relative to the
// directory of the code location, where the steps start: in the plan phase and in the
// apply phase, for both users of the steps.
func TestPlanInTheCodeDirectory(t *testing.T) {
	t.Parallel()

	for _, dir := range []string{"", "infra", "infra/net", "live"} {
		for name, user := range eachUser() {
			t.Run(dir+"/"+name, func(t *testing.T) {
				t.Parallel()
				planAndApplyIn(t, dir, user)
			})
		}
	}
}

// planAndApplyIn runs a plan phase and an apply phase with the code location dir.
func planAndApplyIn(t *testing.T, dir string, user stepUserOf) {
	t.Helper()

	plan := newFake(planStep("plan", "printf %s '"+planText+"' > tfplan", output(planKind, planPath)))
	giveCode(t, plan)

	apply := applyFake(t, step("apply", "cat", "main.tf", planPath))

	for _, f := range []*fakeServer{plan, apply} {
		f.assignment.Source.Directory = dir

		cfg := config(t, f)
		user(t, cfg)
		wantExit(t, cfg, launcher.ExitOK)

		if f.finish == nil || !f.finish.Succeeded {
			t.Fatalf("finish of the %s phase = %+v, want success", f.assignment.Phase, f.finish)
		}
	}

	if plan.planParts[planKind] != planText || len(plan.commits) != 1 {
		t.Errorf("the stored parts are %q, want the plan", plan.planParts)
	}

	if got := apply.log("apply"); !strings.Contains(got, "the code") || !strings.HasSuffix(got, planText) {
		t.Errorf("log of apply = %q, want the code and the plan", got)
	}
}

// TestAChangedPlanStopsTheNextStep checks that a step that changes the plan file
// stops the phase: the launcher compares the file before each step.
func TestAChangedPlanStopsTheNextStep(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "started")
	f := applyFake(t, step("apply-init", "sh", "-c", "echo other > tfplan"), step("apply", "touch", marker))
	wantExit(t, config(t, f), launcher.ExitOK)
	wantFailed(t, f, `step apply: the file "tfplan" is not the plan of the plan phase`)

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the apply step started with another plan")
	}
}

// TestThePlanDownloadIsTriedAgain checks that a second read replaces the part
// of the content that the first read left.
func TestThePlanDownloadIsTriedAgain(t *testing.T) {
	t.Parallel()

	f := applyFake(t, step("apply", "cat", planPath))
	f.streamAnswer = func(n int, req *session.StreamRequest) (*session.Response, error) {
		if n > 1 {
			return f.servePart(req)
		}

		_, err := io.Copy(
			req.Sink,
			bytes.NewReader([]byte("a longer part of another content, then nothing")),
		)
		if err != nil {
			return nil, fmt.Errorf("sink: %w", err)
		}

		return nil, io.ErrUnexpectedEOF
	}

	wantExit(t, config(t, f), launcher.ExitOK)

	if !strings.HasSuffix(f.log("apply"), "\n"+planText) {
		t.Fatalf("log of apply = %q, want the plan alone", f.log("apply"))
	}
}

// TestAPlanFileThatChangesNamesTheFile cuts the plan file between its hash and its
// upload, and the server refuses the broken body. The reason names the file and not
// the server, and the launcher does not upload the file again.
func TestAPlanFileThatChangesNamesTheFile(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("plan", "printf %s '"+planText+"' > tfplan", output(planKind, planPath)))
	cfg := config(t, f)
	file := filepath.Join(cfg.workDir, "checkout", planPath)

	f.streamAnswer = func(_ int, req *session.StreamRequest) (*session.Response, error) {
		if err := os.Truncate(file, 2); err != nil {
			t.Errorf("truncate: %v", err)
		}

		if body, err := io.ReadAll(req.Body); err == nil {
			t.Errorf("the body = %q, want an error", body)
		}

		return refusal(400, protocol.ErrorInvalid), nil
	}

	wantExit(t, cfg, launcher.ExitOK)
	wantFailed(t, f, "the launcher could not store the plan of the phase: the plan file could not be read")

	if f.streams != 1 {
		t.Errorf("the launcher sent the file %d times, want 1", f.streams)
	}
}

// TestALostClaimWinsOverABrokenPlanFile cuts the plan file during its upload, and the
// server answers that the claim is lost. The launcher then reports nothing.
func TestALostClaimWinsOverABrokenPlanFile(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("plan", "printf %s '"+planText+"' > tfplan", output(planKind, planPath)))
	cfg := config(t, f)
	file := filepath.Join(cfg.workDir, "checkout", planPath)

	f.streamAnswer = func(_ int, req *session.StreamRequest) (*session.Response, error) {
		if err := os.Truncate(file, 2); err != nil {
			t.Errorf("truncate: %v", err)
		}

		if body, err := io.ReadAll(req.Body); err == nil {
			t.Errorf("the body = %q, want an error", body)
		}

		return refusal(409, protocol.ErrorClaimLost), nil
	}

	wantExit(t, cfg, launcher.ExitClaimLost)

	if f.finish != nil {
		t.Errorf("finish = %+v, want no report", f.finish)
	}
}

// TestAPlanFileThatGoesAwayNamesTheFile deletes the file during the download of the
// plan. The server sent all of the plan, so the reason does not blame it.
func TestAPlanFileThatGoesAwayNamesTheFile(t *testing.T) {
	t.Parallel()

	f := applyFake(t, step("apply", "true"))
	cfg := config(t, f)
	file := filepath.Join(cfg.workDir, "checkout", "infra", planPath)

	f.streamAnswer = func(_ int, req *session.StreamRequest) (*session.Response, error) {
		if err := os.Remove(file); err != nil {
			t.Errorf("remove: %v", err)
		}

		return f.servePart(req)
	}

	wantExit(t, cfg, launcher.ExitOK)
	wantFailed(t, f, "the launcher could not read the plan to apply: the plan file does not exist")
}

// TestATransportWithNoStreamsStoresNoPlan checks that a transport that cannot
// stream fails the phase closed.
func TestATransportWithNoStreamsStoresNoPlan(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("plan", "echo x > tfplan", output(planKind, planPath)))
	cfg := config(t, f)
	cfg.Client.Transport = struct{ session.Transport }{f}

	wantExit(t, cfg, launcher.ExitOK)
	wantFailed(t, f, "could not store the plan of the phase")
}
