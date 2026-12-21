package run_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// planText is the content of a plan. No log can hold it.
const planText = "PLAN-CONTENT-that-no-log-holds"

const planRoute = "/runner/v1/session/plan/"

// planRoutes is the plan side of fakeServer.
type planRoutes struct {
	// answer replaces the answer to a plan call when it returns one. It runs
	// without the lock. call is the end of the path, such as "commit".
	answer func(call string) *session.Response
	// stored holds the parts that a read answers.
	stored map[string]string
	// staged holds the content of each uploaded part.
	staged  map[string]string
	commits []protocol.PlanCommit
	calls   []string
}

// planCall answers a call of a plan route, and returns nil for another call.
func (f *fakeServer) planCall(req *session.Request) *session.Response {
	call, ok := strings.CutPrefix(req.Path, planRoute)
	if !ok {
		return nil
	}

	f.mu.Lock()
	f.plan.calls = append(f.plan.calls, call)
	hook := f.plan.answer
	f.mu.Unlock()

	if hook != nil {
		if resp := hook(call); resp != nil {
			return resp
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if part, isPart := strings.CutPrefix(call, "parts/"); isPart {
		return &session.Response{Status: 200, Body: []byte(f.plan.stored[part]), RetryAfter: 0}
	}

	if part, isUpload := strings.CutPrefix(call, "uploads/"); isUpload {
		if f.plan.staged == nil {
			f.plan.staged = map[string]string{}
		}

		f.plan.staged[part] = string(req.Body)

		return noBody()
	}

	var c protocol.PlanCommit
	if !decode(req.Body, &c) {
		return refusal(400, protocol.ErrorInvalid)
	}

	f.plan.commits = append(f.plan.commits, c)

	return noBody()
}

// planStep returns a step of a plan phase that runs script in a shell and
// declares outputs.
func planStep(script string, outputs ...protocol.Output) protocol.Step {
	s := step("plan", "sh", "-c", script)
	s.Outputs = outputs

	return s
}

func applyOutput(path string) protocol.Output {
	return protocol.Output{Kind: "plan-apply", Path: path, Needed: true}
}

func displayOutput(path string) protocol.Output {
	return protocol.Output{Kind: "plan-display", Path: path, Needed: false}
}

// applyPart is the part plan-apply with the content text for the file path.
func applyPart(text, path string) protocol.PlanPart {
	return protocol.PlanPart{Kind: "plan-apply", Size: int64(len(text)), SHA256: sum(text), Path: path}
}

func displayPart(text, path string) protocol.PlanPart {
	return protocol.PlanPart{Kind: "plan-display", Size: int64(len(text)), SHA256: sum(text), Path: path}
}

// applyFake returns a server with an apply phase that applies parts, and that
// stores planText as each part.
func applyFake(s protocol.Step, parts ...protocol.PlanPart) *fakeServer {
	f := newFake(s)
	f.assignment.Phase = "apply"
	f.assignment.Plan = &protocol.Plan{ID: "pln-1", Parts: parts}
	f.plan.stored = map[string]string{"plan-apply": planText, "plan-display": planText}

	return f
}

// wantFailedPhase checks that the phase failed with a reason that contains
// message, and that one audit record of the phase holds the reason.
func wantFailedPhase(t *testing.T, f *fakeServer, cfg runConfig, message string) {
	t.Helper()

	if f.finish == nil || f.finish.Succeeded || !strings.Contains(f.finish.Message, message) {
		t.Fatalf("finish = %+v, want failed with %q", f.finish, message)
	}

	if strings.ContainsAny(f.finish.Message, "\r\n") {
		t.Fatalf("the reason %q has more than one line", f.finish.Message)
	}

	if !slices.ContainsFunc(cfg.audit.calls, func(c auditRefusal) bool {
		return c.step == "" && c.reason == f.finish.Message
	}) {
		t.Fatalf("audit calls = %+v, want the refusal %q", cfg.audit.calls, f.finish.Message)
	}
}

// wantNoPlanText checks that no message, no step log, no reason and no audit
// record holds the content of the plan.
func wantNoPlanText(t *testing.T, f *fakeServer, cfg runConfig) {
	t.Helper()

	texts := []string{cfg.messages.String(), f.log("plan")}
	if f.finish != nil {
		texts = append(texts, f.finish.Message)
	}

	for _, c := range cfg.audit.calls {
		texts = append(texts, c.reason)
	}

	for _, text := range texts {
		if strings.Contains(text, planText) {
			t.Fatalf("a log or a reason holds the content of the plan: %q", text)
		}
	}
}

// checkoutFile returns the path of the file name in the checkout of cfg.
func checkoutFile(cfg runConfig, name string) string {
	return filepath.Join(cfg.workDir, "checkout", name)
}

// TestPlanPhaseStoresItsOutputs checks the upload and the one commit of each
// declared output, with the size and the hash of the content. Two steps that
// declare one file give one part.
func TestPlanPhaseStoresItsOutputs(t *testing.T) {
	t.Parallel()

	first := planStep("mkdir out", applyOutput("tfplan"))
	first.Name = "prepare"

	f := newFake(first, planStep("printf %s '"+planText+"' > tfplan; printf %s '{}' > out/plan.json",
		applyOutput("tfplan"), displayOutput("out/plan.json")))
	cfg := config(t, f)
	wantExit(t, cfg, launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded {
		t.Fatalf("finish = %+v, want success", f.finish)
	}

	if want := []string{"uploads/plan-apply", "uploads/plan-display", "commit"}; !slices.Equal(f.plan.calls, want) {
		t.Fatalf("plan calls = %v, want %v", f.plan.calls, want)
	}

	if f.plan.staged["plan-apply"] != planText || f.plan.staged["plan-display"] != "{}" {
		t.Fatalf("uploaded parts = %q", f.plan.staged)
	}

	want := []protocol.PlanPart{applyPart(planText, ""), displayPart("{}", "")}
	if len(f.plan.commits) != 1 || !slices.Equal(f.plan.commits[0].Parts, want) {
		t.Fatalf("commits = %+v, want one with %+v", f.plan.commits, want)
	}

	wantNoPlanText(t, f, cfg)
}

// TestPhasesThatStoreNoPlan checks that a plan phase with no declared output,
// a failed plan phase and a phase of another kind make no plan call.
func TestPhasesThatStoreNoPlan(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		phase     string
		step      protocol.Step
		succeeded bool
	}{
		{"no declared output", "plan", planStep("echo x > tfplan"), true},
		{"a failed step", "plan", planStep("echo x > tfplan; exit 3", applyOutput("tfplan")), false},
		{"another phase", "apply", planStep("echo x > tfplan", displayOutput("tfplan")), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(tc.step)
			f.assignment.Phase = tc.phase
			wantExit(t, config(t, f), launcher.ExitOK)

			if len(f.plan.calls) != 0 || f.finish == nil || f.finish.Succeeded != tc.succeeded {
				t.Fatalf("plan calls = %v, finish = %+v; want no call and succeeded %v", f.plan.calls, f.finish,
					tc.succeeded)
			}

			noted := strings.Contains(f.log("plan"), "the outputs of this step are not uploaded")
			if noted != (tc.phase == "apply") {
				t.Fatalf("log = %q, want the note in a phase that is not a plan phase only", f.log("plan"))
			}
		})
	}
}

// TestAPlanOutputThatIsNotAFileFailsThePhase checks each hostile output that
// a step can leave: the phase fails, nothing is uploaded and nothing committed.
func TestAPlanOutputThatIsNotAFileFailsThePhase(t *testing.T) {
	t.Parallel()

	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte(planText), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	cases := []struct {
		name, script, path string
		want               error
	}{
		{"no file", "true", "tfplan", stepchild.ErrPlanMissing},
		{"no directory", "true", "out/tfplan", stepchild.ErrPlanMissing},
		{"a link out of the checkout", "ln -s " + outside + " tfplan", "tfplan", stepchild.ErrPlanFile},
		{"a link in the checkout", "echo x > a; ln -s a tfplan", "tfplan", stepchild.ErrPlanFile},
		{
			"a directory that is a link out", "ln -s " + filepath.Dir(outside) + " out", "out/secret",
			stepchild.ErrPlanPath,
		},
		{"a FIFO", "mkfifo tfplan", "tfplan", stepchild.ErrPlanFile},
		{"a directory", "mkdir tfplan", "tfplan", stepchild.ErrPlanFile},
		{
			"a file that is too large", "dd if=/dev/zero of=tfplan bs=1 count=1 seek=268435456", "tfplan",
			stepchild.ErrPlanTooLarge,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(planStep(tc.script, applyOutput(tc.path)))
			cfg := config(t, f)
			wantExit(t, cfg, launcher.ExitOK)

			wantFailedPhase(t, f, cfg, "could not read the output plan-apply: "+tc.want.Error())
			wantNoPlanText(t, f, cfg)

			if len(f.plan.calls) != 0 {
				t.Fatalf("plan calls = %v, want none", f.plan.calls)
			}
		})
	}
}

// TestPlanAssignmentsAreChecked checks the plan and the outputs of a hostile
// assignment: the phase fails before a step starts and before a plan call.
func TestPlanAssignmentsAreChecked(t *testing.T) {
	t.Parallel()

	outputs := func(outputs ...protocol.Output) func(f *fakeServer) {
		return func(f *fakeServer) { f.assignment.Plan, f.assignment.Steps[0].Outputs = nil, outputs }
	}
	parts := func(parts ...protocol.PlanPart) func(f *fakeServer) {
		return func(f *fakeServer) { f.assignment.Phase, f.assignment.Plan.Parts = "apply", parts }
	}
	changed := func(change func(p *protocol.PlanPart)) func(f *fakeServer) {
		p := applyPart(planText, "tfplan")
		change(&p)

		return parts(p)
	}

	cases := []struct {
		name    string
		change  func(f *fakeServer)
		message string
	}{
		{"an unknown output", outputs(protocol.Output{Kind: "log\r\n", Path: "a", Needed: true}), "not a plan output"},
		{"an output above the checkout", outputs(applyOutput("../a")), "not a path inside the checkout"},
		{"an absolute output", outputs(applyOutput("/etc/passwd")), "not a path inside the checkout"},
		{"an output with a line feed", outputs(applyOutput("a\nb")), "not a path inside the checkout"},
		{"two files for one output", outputs(applyOutput("a"), applyOutput("b")), "two steps declare different files"},
		{"one file for two outputs", outputs(applyOutput("a"), displayOutput("a")), "two outputs name the same file"},
		{"a needed output of an apply phase", func(f *fakeServer) {
			outputs(applyOutput("a"))(f)
			f.assignment.Phase = "apply"
		}, "a later phase needs an output"},
		{"a plan in a plan phase", func(*fakeServer) {}, "not an apply phase has a plan"},
		{"no part", parts(), "no part plan-apply"},
		{"no apply part", parts(displayPart("x", "a")), "no part plan-apply"},
		{"an unknown part", changed(func(p *protocol.PlanPart) { p.Kind = "../x" }), "an unknown part"},
		{
			"a part twice", parts(applyPart("x", "a"), applyPart("x", "b")),
			"the part plan-apply twice",
		},
		{"a negative size", changed(func(p *protocol.PlanPart) { p.Size = -1 }), "no valid size"},
		{
			"a size that is too large",
			changed(func(p *protocol.PlanPart) { p.Size = job.MaxPlanPart + 1 }),
			"no valid size",
		},
		{"a short hash", changed(func(p *protocol.PlanPart) { p.SHA256 = "abcd" }), "no valid size"},
		{"no path", changed(func(p *protocol.PlanPart) { p.Path = "" }), "names the file of the plan part"},
		{
			"a path above the checkout",
			changed(func(p *protocol.PlanPart) { p.Path = "../steps/a" }),
			"is not a path inside the checkout",
		},
		{
			"an absolute path",
			changed(func(p *protocol.PlanPart) { p.Path = "/etc/cron.d/a" }),
			"is not a path inside the checkout",
		},
		{
			"the checkout itself",
			changed(func(p *protocol.PlanPart) { p.Path = "." }),
			"is not a path inside the checkout",
		},
		{
			"two parts with one path", parts(applyPart("x", "a"), displayPart("x", "a")),
			"name the same file",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := applyFake(step("plan", "true"), applyPart(planText, "tfplan"))
			f.assignment.Phase = "plan"
			tc.change(f)

			cfg := config(t, f)
			wantExit(t, cfg, launcher.ExitOK)
			wantFailedPhase(t, f, cfg, tc.message)

			if len(f.begun) != 0 || len(f.plan.calls) != 0 {
				t.Fatalf("begun = %v, plan calls = %v; want none", f.begun, f.plan.calls)
			}
		})
	}
}

// TestApplyPhaseGetsItsPlanBeforeTheFirstStep checks that the step reads each
// part at its path, that the files have mode 0600, and that no log holds the
// content.
func TestApplyPhaseGetsItsPlanBeforeTheFirstStep(t *testing.T) {
	t.Parallel()

	f := applyFake(planStep("test -s tfplan && test -s out/deep/plan.json"),
		applyPart(planText, "tfplan"), displayPart(planText, "out/deep/plan.json"))
	cfg := config(t, f)
	wantExit(t, cfg, launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded {
		t.Fatalf("finish = %+v, want success; log %q", f.finish, f.log("plan"))
	}

	for name, mode := range map[string]os.FileMode{
		"tfplan": 0o600, "out/deep/plan.json": 0o600, "out": os.ModeDir | 0o700, "out/deep": os.ModeDir | 0o700,
	} {
		info, err := os.Lstat(checkoutFile(cfg, name))
		if err != nil || info.Mode() != mode {
			t.Fatalf("%s = %v, %v, want mode %v", name, info, err, mode)
		}

		if info.IsDir() {
			continue
		}

		if got, err := os.ReadFile(checkoutFile(cfg, name)); err != nil || string(got) != planText {
			t.Fatalf("%s = %q, %v, want the plan", name, got, err)
		}
	}

	wantNoPlanText(t, f, cfg)
}

// failedPlanCall is one case of TestAFailedPlanCallStartsNothingMore.
type failedPlanCall struct {
	name    string
	phase   string
	call    string
	answer  *session.Response
	code    launcher.ExitCode
	message string
}

// TestAFailedPlanCallStartsNothingMore checks each failed answer of a plan
// call. An apply phase starts no step and keeps no file, a plan phase does not
// succeed, and a lost claim reports nothing.
func TestAFailedPlanCallStartsNothingMore(t *testing.T) {
	t.Parallel()

	content := func(text string) *session.Response {
		return &session.Response{Status: 200, Body: []byte(text), RetryAfter: 0}
	}
	other := strings.Repeat("x", len(planText))

	const (
		read, upload, commit = "parts/plan-apply", "uploads/plan-apply", "commit"
		ok, lost             = launcher.ExitOK, launcher.ExitClaimLost
		mismatch             = "does not have the size and the SHA-256"
	)

	cases := []failedPlanCall{
		{"read other content", "apply", read, content(other), ok, mismatch},
		{"read short content", "apply", read, content("x"), ok, mismatch},
		{"read long content", "apply", read, content(planText + "x"), ok, mismatch},
		{"read stale", "apply", read, refusal(409, protocol.ErrorPlanStale), ok, "the plan is stale"},
		{"read refused", "apply", read, refusal(404, protocol.ErrorNotFound), ok, "the server refused the call"},
		{"read unavailable", "apply", read, refusal(503, protocol.ErrorUnavailable), ok, "the server did not answer"},
		{"read with a lost claim", "apply", read, refusal(409, protocol.ErrorClaimLost), lost, ""},
		{"upload refused", "plan", upload, refusal(400, protocol.ErrorInvalid), ok, "the server refused the call"},
		{"upload with a lost claim", "plan", upload, refusal(409, protocol.ErrorClaimLost), lost, ""},
		{"commit refused", "plan", commit, refusal(409, protocol.ErrorConflict), ok, "the server refused the call"},
		{"commit stale", "plan", commit, refusal(409, protocol.ErrorPlanStale), ok, "the plan is stale"},
		{"commit canceled", "plan", commit, refusal(409, protocol.ErrorCanceled), ok, "the job was canceled"},
		{
			"commit unavailable",
			"plan",
			commit,
			refusal(503, protocol.ErrorUnavailable),
			ok,
			"the server did not answer",
		},
		{"commit with a lost claim", "plan", commit, refusal(409, protocol.ErrorClaimLost), lost, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkFailedPlanCall(t, tc)
		})
	}
}

func checkFailedPlanCall(t *testing.T, tc failedPlanCall) {
	t.Helper()

	f := newFake(planStep("printf %s '"+planText+"' > tfplan", applyOutput("tfplan")))
	if tc.phase == "apply" {
		f = applyFake(planStep("true"), applyPart(planText, "tfplan"))
	}

	f.plan.answer = func(call string) *session.Response {
		if call == tc.call {
			return tc.answer
		}

		return nil
	}

	cfg := config(t, f)
	wantExit(t, cfg, tc.code)
	wantNoPlanText(t, f, cfg)

	if tc.phase == "apply" {
		wantNothingPlaced(t, f, cfg)
	}

	if tc.message == "" {
		if f.finishes != 0 {
			t.Fatalf("finishes = %d, want no report after a lost claim", f.finishes)
		}

		return
	}

	wantFailedPhase(t, f, cfg, tc.message)
}

// wantNothingPlaced checks that no step began and that the checkout has no
// plan.
func wantNothingPlaced(t *testing.T, f *fakeServer, cfg runConfig) {
	t.Helper()

	if len(f.begun) != 0 {
		t.Fatalf("begun = %v, want no step", f.begun)
	}

	if _, err := os.Lstat(checkoutFile(cfg, "tfplan")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the plan file: %v, want none", err)
	}
}

// cancelDuring makes f cancel the job while it answers the plan call. The
// answer waits for the renewal after the one that said canceled, so that the
// launcher knows the cancel before it reads the answer.
func cancelDuring(f *fakeServer, call string) {
	armed, delivered := make(chan struct{}), make(chan struct{})

	f.plan.answer = func(got string) *session.Response {
		if got == call {
			close(armed)
			<-delivered
		}

		return nil
	}

	canceled := 0

	f.renew = func(int) *session.Response {
		select {
		case <-armed:
		default:
			return nil
		}

		canceled++
		if canceled == 2 {
			close(delivered)
		}

		return answer(200, &protocol.RenewResponse{ExpiresAt: time.Time{}, Canceled: true, SessionOpen: false})
	}
}

// TestACancelDuringAPlanCallStopsTheTransfer checks the checks between the
// calls: a plan that arrives after the cancel is not written, and a canceled
// plan phase uploads no more part and commits nothing.
func TestACancelDuringAPlanCallStopsTheTransfer(t *testing.T) {
	t.Parallel()

	t.Run("download", func(t *testing.T) {
		t.Parallel()

		f := applyFake(planStep("true"), applyPart(planText, "tfplan"))
		cancelDuring(f, "parts/plan-apply")

		cfg := config(t, f)
		wantExit(t, cfg, launcher.ExitOK)
		wantFailedPhase(t, f, cfg, "the job was canceled")
		wantNothingPlaced(t, f, cfg)
	})

	for _, tc := range []struct {
		name  string
		call  string
		calls []string
	}{
		{"first upload", "uploads/plan-apply", []string{"uploads/plan-apply"}},
		{"last upload", "uploads/plan-display", []string{"uploads/plan-apply", "uploads/plan-display"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(planStep("echo x > a; echo y > b", applyOutput("a"), displayOutput("b")))
			cancelDuring(f, tc.call)

			cfg := config(t, f)
			wantExit(t, cfg, launcher.ExitOK)
			wantFailedPhase(t, f, cfg, "the job was canceled")

			if !slices.Equal(f.plan.calls, tc.calls) {
				t.Fatalf("plan calls = %v, want %v", f.plan.calls, tc.calls)
			}
		})
	}
}

// TestAStopBeforeTheRunReadsNoPlan checks the stop signal before the first
// download.
func TestAStopBeforeTheRunReadsNoPlan(t *testing.T) {
	t.Parallel()

	f := applyFake(planStep("true"), applyPart(planText, "tfplan"))
	cfg := config(t, f)
	stopBeforeTheRun(f, cfg)
	wantExit(t, cfg, launcher.ExitOK)
	wantFailedPhase(t, f, cfg, "the launcher got a stop signal")

	if len(f.plan.calls) != 0 {
		t.Fatalf("plan calls = %v, want none", f.plan.calls)
	}
}

// TestAPlanNeverReplacesAnEntry checks that the launcher writes no plan over a
// file, over a link, or through a link out of the checkout.
func TestAPlanNeverReplacesAnEntry(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		path string
		want error
	}{
		{"a file", "file", stepchild.ErrPlanExists},
		{"a link", "link", stepchild.ErrPlanExists},
		{"a directory that is a link", "dir/tfplan", stepchild.ErrPlanPath},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := applyFake(planStep("true"), applyPart(planText, tc.path))
			cfg := config(t, f)
			outside := t.TempDir()

			if err := os.Mkdir(filepath.Join(cfg.workDir, "checkout"), 0o700); err != nil {
				t.Fatalf("mkdir: %v", err)
			}

			err := errors.Join(
				os.WriteFile(checkoutFile(cfg, "file"), []byte("keep"), 0o600),
				os.Symlink(filepath.Join(outside, "new"), checkoutFile(cfg, "link")),
				os.Symlink(outside, checkoutFile(cfg, "dir")),
			)
			if err != nil {
				t.Fatalf("prepare the checkout: %v", err)
			}

			wantExit(t, cfg, launcher.ExitOK)
			wantFailedPhase(t, f, cfg, "could not write the plan part plan-apply: "+tc.want.Error())

			left, err := os.ReadDir(outside)
			if err != nil || len(left) != 0 || len(f.begun) != 0 {
				t.Fatalf("outside = %v, %v, begun = %v; want nothing written and no step", left, err, f.begun)
			}

			if got, err := os.ReadFile(checkoutFile(cfg, "file")); err != nil || string(got) != "keep" {
				t.Fatalf("file = %q, %v, want it unchanged", got, err)
			}
		})
	}
}

// TestARestartKeepsThePlanInTheCheckout checks that a launcher that finds the
// state of a step does not read the plan again: the first step starts only
// after the plan is in the checkout.
func TestARestartKeepsThePlanInTheCheckout(t *testing.T) {
	t.Parallel()

	first := planStep("true")
	first.Name = "first"

	f := applyFake(first, applyPart(planText, "tfplan"))
	cfg := config(t, f)
	wantExit(t, cfg, launcher.ExitOK)

	// The same work directory and the same state, with a new session.
	again := applyFake(first, applyPart(planText, "tfplan"))
	second := config(t, again)
	second.WorkDir, second.StepState = cfg.WorkDir, cfg.store
	run.Run(t.Context(), second.Config)

	if len(again.plan.calls) != 0 {
		t.Fatalf("plan calls after the restart = %v, want none", again.plan.calls)
	}

	if got, err := os.ReadFile(checkoutFile(cfg, "tfplan")); err != nil || string(got) != planText {
		t.Fatalf("the plan file after the restart = %q, %v, want it kept", got, err)
	}
}

// TestTheLargestPlanFileIsTheLargestPart checks that the step child reads and
// writes each part that the server stores.
func TestTheLargestPlanFileIsTheLargestPart(t *testing.T) {
	t.Parallel()

	if stepchild.MaxPlanBytes != job.MaxPlanPart {
		t.Fatalf("MaxPlanBytes = %d, want %d", stepchild.MaxPlanBytes, job.MaxPlanPart)
	}
}
