package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// stepResult is the end of one step: the exit code of its process, -1 when
// no process ended on its own, and the reason why the phase fails when the
// exit code does not tell it.
type stepResult struct {
	exitCode int
	reason   string
}

// stepLog is the log that a step sent: the number of chunks and the SHA-256
// of the masked output.
type stepLog struct {
	chunks int
	sha256 string
}

// signalExitBase is added to a signal number: a step that a signal ends
// reports 128 plus the signal number.
const signalExitBase = 128

// signalCode returns 128 plus the signal number when the signal ended the
// process, and code when it did not.
func signalCode(exit *exec.ExitError, code int) int {
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return signalExitBase + int(status.Signal())
	}

	return code
}

// StepInvalidCode is the error code of a step argument list that the
// launcher refuses before start.
const StepInvalidCode = "launcher.step-invalid"

// The limits of the argument list of one step.
const (
	maxStepArgs      = 256
	maxStepArgsBytes = 131072
)

// CheckStepArgs checks the argument list of a step before start: 1 to 256
// arguments, at most 131072 bytes in total, no NUL byte, and a program that
// is a bare name or a clean absolute path. It starts nothing and reads no
// file. The error wraps ErrStepRefused.
//
// Defense in depth: the settings write and the job intake refuse the same
// steps with job.ValidateSteps, and the command `opendustpan job steps
// validate` runs the same rule on a file. This check stays at run time so that
// a step list that reaches the launcher by another way never starts a process,
// and it relies on none of those layers.
func CheckStepArgs(args []string) error {
	if len(args) == 0 || args[0] == "" {
		return fmt.Errorf("%w: the step has no program", ErrStepRefused)
	}

	if len(args) > maxStepArgs {
		return fmt.Errorf("%w: the step has %d arguments, above 256", ErrStepRefused, len(args))
	}

	size := 0

	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return fmt.Errorf("%w: an argument of the step holds a NUL byte", ErrStepRefused)
		}

		size += len(a)
	}

	if size > maxStepArgsBytes {
		return fmt.Errorf("%w: the arguments of the step hold more than 131072 bytes", ErrStepRefused)
	}

	prog := args[0]

	if filepath.IsAbs(prog) {
		if filepath.Clean(prog) != prog {
			return fmt.Errorf("%w: the program of the step is not a clean absolute path", ErrStepRefused)
		}

		return nil
	}

	if strings.ContainsRune(prog, '/') {
		return fmt.Errorf("%w: the program of the step is not a bare name or an absolute path", ErrStepRefused)
	}

	return nil
}

// The limits of the log stream of one step.
const (
	// MaxChunkSize is the largest log chunk that the launcher sends.
	MaxChunkSize = 64 << 10
	// MaxChunksPerSecond is the largest number of log chunks that the
	// launcher sends for one step in one second.
	MaxChunksPerSecond = 100
)

// StartStep is the checked start of one step: it validates the step, starts
// the process with no shell, and streams its output. It calls onStart with
// the process ID once the process runs; when onStart fails, it ends the
// process and the step fails. It does not record the begin or end of the
// step in the session; the caller does that.
func (r *phaseRun) StartStep(
	ctx context.Context, claim string, step *protocol.Step, onStart func(pid int) error,
) (stepResult, stepLog) {
	if err := r.authorizeClaimAtUse(ctx, claim, step.Name, "open"); err != nil {
		r.recordStepRefusal(ctx, step.Name, "the claim of the step cannot be authorized at open")

		return r.callFailed("authorize the step start", err), stepLog{chunks: 0, sha256: ""}
	}

	logs := newLogSink(ctx, r, claim, step.Name)
	logs.put = r.streamChunk(ctx, claim, step.Name)

	// Defense in depth: Run refuses a chunk size above MaxChunkSize; this
	// check stays so that a new caller of StartStep that skips Run never
	// sends a larger chunk.
	if logs.size > MaxChunkSize {
		reason := fmt.Sprintf("the log chunk size %d is above %d bytes", logs.size, MaxChunkSize)
		r.recordStepRefusal(ctx, step.Name, reason)

		return stepResult{exitCode: -1, reason: reason}, stepLog{chunks: 0, sha256: ""}
	}

	masker := launcher.NewMasker(logs.add)

	if err := masker.Add([]byte(r.cfg.Handoff)); err != nil {
		reason := "the launcher cannot mask the secrets of the step"
		r.recordStepRefusal(ctx, step.Name, reason)

		return stepResult{exitCode: -1, reason: reason}, stepLog{chunks: 0, sha256: ""}
	}

	stopFlush := logs.flushEvery(r.flushEvery())
	res := r.execStep(ctx, step, masker, onStart)

	if err := masker.Close(); err != nil {
		r.log.WarnContext(ctx, "close the log of the step", slog.String("step", step.Name), slog.Any("error", err))
	}

	stopFlush()
	logs.finish()

	if logs.failure() != nil && res.reason == "" && !r.isLost() {
		res.reason = "the log of the step could not be stored"
	}

	return res, stepLog{chunks: logs.chunks, sha256: logs.sum()}
}

// ReportExit records the end of the step in the session once under the
// claim of the session.
func (r *phaseRun) ReportExit(ctx context.Context, claim, name string, end protocol.StepEnd) error {
	if err := r.authorizeClaimAtUse(ctx, claim, name, "exit"); err != nil {
		r.recordStepRefusal(ctx, name, "the claim of the step cannot be authorized at exit")

		return err
	}

	return r.retry(ctx, func() error { return r.sess.EndStep(ctx, name, end) })
}

// minChunkGap is the shortest time between two log chunks of one step.
const minChunkGap = time.Second / MaxChunksPerSecond

// streamChunk returns the upload of the log chunks of the step name, with
// its retries. Each chunk checks the claim first, holds at most
// MaxChunkSize bytes, and waits so that the step sends at most
// MaxChunksPerSecond chunks in one second. The log sink calls it under its
// lock, one chunk at a time.
func (r *phaseRun) streamChunk(ctx context.Context, claim, name string) func(seq int, chunk []byte) error {
	var last time.Time

	return func(seq int, chunk []byte) error {
		if err := r.authorizeClaimAtUse(ctx, claim, name, "stream"); err != nil {
			r.recordStepRefusal(ctx, name, "the claim of the step cannot be authorized at stream")

			return err
		}

		// Defense in depth: StartStep and Run refuse a chunk size above
		// MaxChunkSize; this check stays so that no caller of the upload sends
		// a larger chunk. It does not rely on the server: the server has its
		// own, separate bound of 1 MiB for a log chunk (job.MaxLogChunk).
		if len(chunk) > MaxChunkSize {
			reason := fmt.Sprintf("the log chunk has %d bytes, above %d", len(chunk), MaxChunkSize)
			r.recordStepRefusal(ctx, name, reason)

			return fmt.Errorf("%w: %s", ErrStepRefused, reason)
		}

		if !last.IsZero() {
			if wait := minChunkGap - time.Since(last); wait > 0 && !waitCtx(ctx, wait) {
				return fmt.Errorf("wait before the log chunk: %w", ctx.Err())
			}
		}

		last = time.Now()

		return r.retry(ctx, func() error { return r.sess.PutLog(ctx, name, seq, chunk) })
	}
}

// waitCtx waits for d and reports false when ctx ended first.
func waitCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// pumpWait is the longest wait for the end of the output of a step after
// its process group ended. A process that left the group can hold the pipe
// open; the launcher then closes its end.
const pumpWait = 5 * time.Second

// runStep records the begin of the step, runs it, sends its log and records
// its end.
func (r *phaseRun) runStep(ctx context.Context, step *protocol.Step) stepResult {
	// Defense in depth: the server checks the names of the steps that it
	// stores, and the session client checks the name of each path; this
	// check stays so that a hostile name never reaches a path or a message.
	if !job.ValidStepName(step.Name) {
		reason := "the step name is not valid"
		// The audit entry names invalidStepLabel, not the hostile name.
		r.recordStepRefusal(ctx, step.Name, reason)

		return stepResult{exitCode: -1, reason: reason}
	}

	claim, err := ClaimKey(r.sess.Assignment.Job, r.sess.Assignment.Phase)
	if err != nil {
		// Fail closed: a step state that names no valid claim could mix the
		// steps of two claims, so the step does not start.
		reason := "the claim of the step has no valid job ID and phase"
		r.recordStepRefusal(ctx, step.Name, reason)

		return stepResult{exitCode: -1, reason: reason}
	}

	st, err := r.steps.Load(claim, step.Name)

	switch {
	case err == nil:
		return r.resumeStep(ctx, st)
	case errors.Is(err, os.ErrNotExist):
		return r.freshStep(ctx, claim, step)
	default:
		// Fail closed: a state file that the launcher cannot read must not
		// lead to a second start of the step. The failure is log-only: the
		// launcher has no local audit sink.
		r.log.WarnContext(ctx, "read the step state", slog.String("step", step.Name), slog.Any("error", err))

		return stepResult{exitCode: -1, reason: "the local step state could not be read"}
	}
}

// storeFailed is the fail-closed result of a local step state that the
// launcher cannot write. The launcher starts no step that it cannot record.
// It writes one log line and no audit record: a local state file I/O failure
// is log-only, because the launcher has no local audit sink.
func (r *phaseRun) storeFailed(ctx context.Context, step string, err error) stepResult {
	r.log.WarnContext(ctx, "write the step state", slog.String("step", step), slog.Any("error", err))

	return stepResult{exitCode: -1, reason: "the local step state could not be stored"}
}

// resumeStep finishes a step that has a state file after a restart. It starts
// no process: a done step reports its stored exit once, and a step that was
// starting or running ended with no exit code, so it reports the exit code -1.
// It ends the process group of a step that was running, once: the state
// that it stores holds no process ID after that.
func (r *phaseRun) resumeStep(ctx context.Context, st StepState) stepResult {
	reason := ""

	switch st.State {
	case StepDone:
		// Defense in depth: the server stores one exit for each step; this
		// local state stays so that a restart never starts a second process
		// and reports the stored exit once.
	case StepStarting, StepRunning:
		reason = "the launcher restarted before the step ended; the step was not started twice"

		// The process group of the step can still run after a restart of
		// the launcher: end it, so that no orphan of the step changes
		// anything after its exit is reported.
		r.endOrphan(ctx, st, hostProcesses())

		st.State = StepDone
		st.ExitCode = -1
		st.Pid = 0
		st.PidStart = ""
		st.FinishedAt = time.Now().UTC()

		if err := r.steps.Save(st); err != nil {
			return r.storeFailed(ctx, st.Name, err)
		}
	default:
		// Fail closed: an unknown state must not start a process.
		reason = "the local step state is not valid"
		r.recordStepRefusal(ctx, st.Name, reason)

		return stepResult{exitCode: -1, reason: reason}
	}

	if !st.Reported {
		if res, failed := r.reportStored(ctx, st); failed {
			return res
		}
	}

	return stepResult{exitCode: st.ExitCode, reason: reason}
}

// reportStored reports the exit of the done state st and stores that the
// server has it. It returns the failed result and true when it fails.
func (r *phaseRun) reportStored(ctx context.Context, st StepState) (stepResult, bool) {
	end := protocol.StepEnd{
		ExitCode: st.ExitCode, StartedAt: st.StartedAt.UTC(), FinishedAt: st.FinishedAt.UTC(),
		LogChunks: st.LogChunks, LogSHA256: st.LogSHA256,
	}

	if err := r.ReportExit(ctx, st.Claim, st.Name, end); err != nil {
		return r.callFailed("record the end of the step", err), true
	}

	st.Reported = true

	if err := r.steps.Save(st); err != nil {
		return r.storeFailed(ctx, st.Name, err), true
	}

	return stepResult{exitCode: 0, reason: ""}, false
}

// freshStep records the begin of a step that has no state file, runs it,
// stores its end and reports it.
func (r *phaseRun) freshStep(ctx context.Context, claim string, step *protocol.Step) stepResult {
	st := StepState{
		Claim: claim, Name: step.Name, State: StepStarting, ExitCode: -1, StartedAt: time.Now().UTC(),
		FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "", NextLogSeq: 0, Pid: 0, PidStart: "", Reported: false,
	}

	if err := r.steps.Save(st); err != nil {
		return r.storeFailed(ctx, step.Name, err)
	}

	if err := r.retry(ctx, func() error { return r.sess.BeginStep(ctx, step.Name) }); err != nil {
		// No process started: remove the starting state, so that the next
		// start does not report a restart for a step that never began. A
		// failure to remove it is log-only.
		if rmErr := r.steps.Remove(claim, step.Name); rmErr != nil {
			r.log.WarnContext(ctx, "remove the step state", slog.String("step", step.Name), slog.Any("error", rmErr))
		}

		return r.callFailed("record the begin of the step", err)
	}

	st.State = StepRunning

	if err := r.steps.Save(st); err != nil {
		return r.storeFailed(ctx, step.Name, err)
	}

	// The state holds the process ID and its start identity while the step
	// runs, so that a restart can end the process group of the step, and only
	// that group. A host with no start identity stores none: a restart then
	// ends no process.
	res, logInfo := r.StartStep(ctx, claim, step, func(pid int) error {
		start, err := hostProcesses().identity(pid)
		if err != nil && !errors.Is(err, errProcessStartUnknown) {
			return err
		}

		return r.steps.Update(claim, step.Name, func(cur *StepState) { cur.Pid, cur.PidStart = pid, start })
	})

	// The log sink saved NextLogSeq after each acknowledged chunk; Update
	// keeps it.
	err := r.steps.Update(claim, step.Name, func(cur *StepState) {
		cur.Pid = 0
		cur.PidStart = ""
		cur.State = StepDone
		cur.ExitCode = res.exitCode
		cur.FinishedAt = time.Now().UTC()
		cur.LogChunks = logInfo.chunks
		cur.LogSHA256 = logInfo.sha256
		st = *cur
	})
	if err != nil {
		return r.storeFailed(ctx, step.Name, err)
	}

	if r.isLost() {
		return res
	}

	if failed, isFailed := r.reportStored(ctx, st); isFailed {
		return failed
	}

	return res
}

// callFailed records a lost claim, or returns the reason of a failed call.
func (r *phaseRun) callFailed(what string, err error) stepResult {
	if errors.Is(err, session.ErrClaimLost) {
		r.markLost()

		return stepResult{exitCode: -1, reason: claimLostReason}
	}

	r.log.Warn("a call of the step failed", slog.String("call", what), slog.Any("error", err))

	return stepResult{exitCode: -1, reason: "the server did not " + what}
}

// flushEvery returns the longest wait of output before it is sent.
func (r *phaseRun) flushEvery() time.Duration {
	if r.cfg.FlushEvery > 0 {
		return r.cfg.FlushEvery
	}

	return DefaultFlushEvery
}

// claimLostReason is the reason of a step whose claim is lost: the renewal
// loop recorded the loss, and the launcher reports nothing more.
const claimLostReason = "the claim is lost"

// The labels of an audit entry for a refusal whose claim or step name is not
// valid. A hostile value never goes into the audit record.
const (
	invalidClaimLabel = "invalid-claim"
	invalidStepLabel  = "invalid-step-name"
)

// recordStepRefusal writes an audit entry for a step refusal that the
// launcher denies before start. It fails closed for the refusal: the step
// still does not start when the audit write fails.
//
// A job ID that is not valid is recorded as invalidClaimLabel, and a step
// name that is not valid as invalidStepLabel.
func (r *phaseRun) recordStepRefusal(ctx context.Context, step, reason string) {
	// Defense in depth: Run refuses a Config with no Audit; this check stays
	// so that a new caller of a step never panics here. The refusal still
	// goes to the launcher log.
	if r.cfg.Audit == nil {
		r.log.WarnContext(ctx, "the step refusal has no audit to record it", slog.String("reason", reason))

		return
	}

	// The record names the claim key of the step: the job ID and the phase.
	// A refusal with no open session has no claim: the record names
	// invalidClaimLabel, so that the refusal still has one audit entry.
	claim := invalidClaimLabel

	// Defense in depth: runStep checks the claim key too; ClaimKey stays here
	// so that a hostile job ID or phase never reaches the audit record. The
	// record then names a fixed label, so that each refusal still has one
	// audit entry.
	if r.sess != nil {
		if key, err := ClaimKey(r.sess.Assignment.Job, r.sess.Assignment.Phase); err == nil {
			claim = key
		}
	}

	if !job.ValidStepName(step) {
		step = invalidStepLabel
	}

	if err := r.cfg.Audit.RecordStepRefusal(ctx, claim, step, reason); err != nil {
		r.log.WarnContext(ctx, "record the step refusal", slog.String("step", step), slog.Any("error", err))
	}
}

// authorizeClaimAtUse checks at the point of use that the session still holds
// its claim, and that the claim key of the step is the claim key of the
// session. A step of another claim is refused.
//
// Defense in depth: the server answers 409 claim-lost to a token of another
// claim; this check does not rely on that answer. It stays so that the
// launcher fails closed at open, stream and exit before it sends a request.
func (r *phaseRun) authorizeClaimAtUse(_ context.Context, claim, step, where string) error {
	if r.isLost() {
		return session.ErrClaimLost
	}

	if r.sess == nil || !job.ValidStepName(step) || r.cfg.Handoff == "" {
		// Fail closed: a missing session, invalid step name, or missing
		// handoff token cannot authorize step work.
		return fmt.Errorf("%w: the step claim cannot be authorized", session.ErrClaimLost)
	}

	switch where {
	case "open", "stream", "exit":
	default:
		// Fail closed: an unknown use point cannot authorize step work.
		return fmt.Errorf("%w: the step claim use is not known", session.ErrClaimLost)
	}

	sessionClaim, err := ClaimKey(r.sess.Assignment.Job, r.sess.Assignment.Phase)
	if err != nil || claim != sessionClaim {
		// Fail closed: a session with no valid claim key, or a step of
		// another claim, is a lost claim.
		return fmt.Errorf("%w: the claim of the step is not the claim of the session", session.ErrClaimLost)
	}

	return nil
}

// refuseStep returns the fail-closed result of a step that this release must
// not start, and whether the step is refused. It starts no process.
func (r *phaseRun) refuseStep(step *protocol.Step, log launcher.Masker) (stepResult, bool) {
	// This release cannot deliver the credentials of a tool step that needs
	// a profile, so the step fails closed before its program starts. A tool
	// step with no profile needs no credentials, and it runs.
	if step.Role == string(job.RoleTool) && r.profile != "" {
		// The profile name comes from the assignment, so it may hold CR or
		// LF: remove both before the name goes into the reason and the log.
		name := strings.NewReplacer("\r", "", "\n", "").Replace(r.profile)
		reason := fmt.Sprintf("this launcher release cannot deliver the credentials of profile %q", name)
		r.note(log, reason)

		return stepResult{exitCode: -1, reason: reason}, true
	}

	// This release cannot upload declared outputs. A step whose output a
	// later phase of the job reads fails closed before its program starts;
	// an output that no later phase reads does not stop the step.
	for _, o := range step.Outputs {
		if !o.Needed {
			continue
		}

		// The kind comes from the assignment, so it may hold CR or LF:
		// remove both before the kind goes into the reason and the log.
		kind := strings.NewReplacer("\r", "", "\n", "").Replace(o.Kind)
		reason := fmt.Sprintf("this launcher release cannot upload output %q that a later phase needs", kind)
		r.note(log, reason)

		return stepResult{exitCode: -1, reason: reason}, true
	}

	// Defense in depth: the renewal loop records a lost claim, and the wait
	// loop kills the process group of a step that runs; this check stays so
	// that a step whose claim is lost before its start never starts a
	// process.
	if r.isLost() {
		return stepResult{exitCode: -1, reason: claimLostReason}, true
	}

	// Defense in depth: the renewal loop records a cancel, and the wait loop
	// interrupts a step that runs; this check stays so that a canceled step
	// never starts a process.
	if r.isCanceled() {
		return stepResult{exitCode: -1, reason: "the job was canceled"}, true
	}

	// Defense in depth: the wait loop interrupts a step that runs at a stop
	// signal; this check stays so that a step after a stop never starts a
	// process.
	if stop := r.cfg.Stop; stop != nil {
		select {
		case <-stop:
			return stepResult{exitCode: -1, reason: "the launcher got a stop signal"}, true
		default:
		}
	}

	return stepResult{exitCode: 0, reason: ""}, false
}

// execStep starts the process of the step and waits for its end, its
// timeout, a cancel, a lost claim or a stop. The output goes to log.
func (r *phaseRun) execStep(
	ctx context.Context, step *protocol.Step, log launcher.Masker, onStart func(pid int) error,
) stepResult {
	if res, refused := r.refuseStep(step, log); refused {
		return res
	}

	// This release does not upload declared outputs. A step whose output a
	// later phase reads was refused above, so a step that reaches this point
	// declares outputs that no later phase reads.
	if len(step.Outputs) > 0 {
		r.note(log, "this launcher release does not upload declared outputs")
	}

	cmd, res, err := r.checkedCommand(ctx, step, log)
	if err != nil {
		return res
	}

	// This release does not deliver credentials. A tool step whose
	// assignment names a profile was refused above, so a tool step that
	// reaches this point runs with no credentials.
	if step.Role == string(job.RoleTool) {
		r.note(log, "this launcher release gives no credentials to a tool step")
	}

	pr, pw, pipeErr := os.Pipe()
	if pipeErr != nil {
		return stepResult{exitCode: -1, reason: "the launcher could not make the pipe of the output"}
	}

	cmd.Stdout, cmd.Stderr = pw, pw

	if err = cmd.Start(); err != nil {
		r.closeFile(pr)
		r.closeFile(pw)
		r.note(log, "the program of the step did not start")

		return stepResult{exitCode: -1, reason: "the program of the step did not start"}
	}

	// The launcher keeps only the read end: the output ends when every
	// process of the step closed the write end.
	r.closeFile(pw)

	pumped := make(chan struct{})

	go func() {
		defer close(pumped)

		if pumpErr := pump(pr, log); pumpErr != nil {
			r.log.WarnContext(
				ctx,
				"read the output of the step",
				slog.String("step", step.Name),
				slog.Any("error", pumpErr),
			)
		}
	}()

	// The process group ends with the step, also the processes that the
	// step left running: waitStarted ends it after the wait.
	res = r.waitStarted(ctx, cmd, step, onStart)

	t := time.NewTimer(pumpWait)

	select {
	case <-pumped:
	case <-t.C:
	}

	t.Stop()
	r.closeFile(pr)
	<-pumped

	return res
}

// startedPID returns the process ID of cmd, and false when cmd is nil or has
// no process.
func startedPID(cmd *exec.Cmd) (int, bool) {
	if cmd == nil || cmd.Process == nil {
		return 0, false
	}

	return cmd.Process.Pid, true
}

// waitStarted gives the process ID of the started step to onStart, and waits
// for the end of the step.
func (r *phaseRun) waitStarted(
	ctx context.Context, cmd *exec.Cmd, step *protocol.Step, onStart func(pid int) error,
) stepResult {
	// Defense in depth: execStep starts the process before it calls this
	// function; this check stays so that a new caller never reads the process
	// ID of a process that did not start. It does not rely on execStep.
	pid, started := startedPID(cmd)
	if !started {
		return stepResult{exitCode: -1, reason: "the process of the step did not start"}
	}

	// Fail closed: a step whose process ID the launcher cannot store could
	// leave an orphan after a restart, so its process group ends at once.
	startErr := onStart(pid)
	if startErr != nil {
		r.killGroup(pid, syscall.SIGKILL)
	}

	res := r.wait(ctx, cmd, step)

	r.killGroup(pid, syscall.SIGKILL)

	if startErr != nil {
		// A local state file I/O failure is log-only: the launcher has no
		// local audit sink, and the server audits what it refuses.
		r.log.WarnContext(ctx, "write the step state", slog.String("step", step.Name), slog.Any("error", startErr))

		return stepResult{exitCode: -1, reason: "the local step state could not be stored"}
	}

	return res
}

// checkedCommand checks the argument list of the step and returns its
// process. On a refusal it writes the reason to the log and to the audit, and
// returns the failed result and ErrStepRefused, with no process. The process
// is never nil when the error is nil. It starts nothing.
func (r *phaseRun) checkedCommand(
	ctx context.Context, step *protocol.Step, log launcher.Masker,
) (*exec.Cmd, stepResult, error) {
	refuse := func(reason string) (*exec.Cmd, stepResult, error) {
		r.note(log, reason)
		r.recordStepRefusal(ctx, step.Name, reason)

		return nil, stepResult{exitCode: -1, reason: reason}, ErrStepRefused
	}

	// Fail closed: an argument list outside the bounds or an unknown program
	// form never starts a process on the runner host.
	if err := CheckStepArgs(step.Args); err != nil {
		return refuse(StepInvalidCode + ": " + err.Error())
	}

	cmd, err := r.command(step)
	if err != nil {
		// Fail closed: CheckStepArgs does not know the program form of the
		// command builder; this check stays so that an unknown program form or
		// a check error never starts a process on the runner host. It does not
		// rely on any check of the server.
		return refuse(err.Error())
	}

	return cmd, stepResult{exitCode: 0, reason: ""}, nil
}

// closeFile closes f, and writes a message when the close fails.
func (r *phaseRun) closeFile(f *os.File) {
	if err := f.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		r.log.Warn("close a pipe of a step", slog.Any("error", err))
	}
}

// note writes one line of the launcher to the log of a step.
func (r *phaseRun) note(log launcher.Masker, text string) {
	if err := log.Mask([]byte(notePrefix + text + "\n")); err != nil {
		r.log.Warn("write to the log of a step", slog.Any("error", err))
	}
}

// orphanKillMessage is the log message before the kill of an orphan process.
const orphanKillMessage = "end the orphan process of the step after a restart"

// endOrphan ends the process group of the step of the state st after a
// restart of the launcher, once. It fails closed: it signals the group only
// when procs shows that the group is still the group of the step, so that a
// process ID that the host gave to another process is never signaled.
func (r *phaseRun) endOrphan(ctx context.Context, st StepState, procs processIdent) {
	// Defense in depth: ownsGroup checks the process ID too; this check stays
	// for a new caller and does not rely on ownsGroup.
	if st.Pid <= 0 {
		return
	}

	owns, why := procs.ownsGroup(st.Pid, st.PidStart)
	if owns {
		// The launcher has no audit sink: this line is the record of the kill.
		r.log.InfoContext(ctx, orphanKillMessage, slog.String("step", st.Name), slog.Int("pid", st.Pid),
			slog.String("reason", "the first process of the step still runs after a restart"))
		r.killGroup(st.Pid, syscall.SIGKILL)

		return
	}

	// The first process of the step may have ended while other processes of
	// its group still run. The group is the group of the step when the host
	// shows that no other process has the ID and the members started after the
	// first process. Only those members get the signal, one by one, and each
	// only when its start time just before the signal is still the start time
	// of the list.
	members, survivorsWhy := procs.survivors(st.Pid, st.PidStart)
	if len(members) == 0 {
		why += "; " + survivorsWhy
	} else {
		killed := 0

		for _, m := range members {
			if !procs.stillRuns(m) {
				continue
			}

			// The launcher has no audit sink: this line is the record of the kill.
			r.log.InfoContext(ctx, orphanKillMessage, slog.String("step", st.Name), slog.Int("pid", m.pid),
				slog.String("reason", "a process of the group of the step runs after a restart"))
			r.killProcess(m.pid)
			killed++
		}

		if killed > 0 {
			return
		}

		why = "each process of the group ended, or its ID belongs to another process now"
	}

	r.log.WarnContext(ctx, "no process of the step was ended after the restart",
		slog.String("step", st.Name), slog.Int("pid", st.Pid), slog.String("reason", why))
	r.recordStepRefusal(ctx, st.Name, "the process group is not the group of the step: "+why)
}

// killProcess sends SIGKILL to the one process pid. A process that ended is not an
// error.
func (r *phaseRun) killProcess(pid int) {
	// Defense in depth: survivors returns only positive process IDs; this check
	// stays so that a new caller never signals the group of the caller (ID 0)
	// or a group (negative ID).
	if pid <= 0 {
		return
	}

	if err := r.kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		r.log.Warn("signal a process of a step", slog.Int("pid", pid), slog.Any("error", err))
	}
}

// killGroup sends sig to the process group of the step whose first process
// is pid. A group with no process left is not an error.
func (r *phaseRun) killGroup(pid int, sig syscall.Signal) {
	if pid <= 0 {
		return
	}

	if err := r.kill(-pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		r.log.Warn("signal the process group of a step", slog.Int("pid", pid), slog.Any("error", err))
	}
}

// stopKind is why the launcher stops a step.
type stopKind int

const (
	stopNone stopKind = iota
	stopTimeout
	stopCanceled
	stopSignal
)

// waiter is the state of the wait for one step.
type waiter struct {
	r *phaseRun
	// pid is the ID of the first process of the step, which leads its group.
	pid  int
	step *protocol.Step
	why  stopKind
	kill <-chan time.Time
}

// interrupt sends SIGINT to the process group once, for the reason k, and
// arms SIGKILL after the grace period.
func (w *waiter) interrupt(k stopKind) {
	if w.why != stopNone {
		return
	}

	w.why = k
	w.r.killGroup(w.pid, syscall.SIGINT)
	w.kill = time.After(w.r.grace(w.step))
}

// wait waits for the end of the process of the step. At the timeout, a
// cancel or a stop, it sends SIGINT to the process group, and SIGKILL after
// the grace period. On a lost claim it sends SIGKILL at once.
func (r *phaseRun) wait(ctx context.Context, cmd *exec.Cmd, step *protocol.Step) stepResult {
	// Defense in depth: waitStarted checks the process too; this check stays so
	// that a new caller never waits for a process that did not start. It does
	// not rely on waitStarted.
	pid, started := startedPID(cmd)
	if !started {
		return stepResult{exitCode: -1, reason: "the process of the step did not start"}
	}

	waited := make(chan error, 1)

	go func() { waited <- cmd.Wait() }()

	timeout := step.Timeout.Std()
	if timeout <= 0 {
		timeout = job.DefaultStepTimeout
	}

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	w := &waiter{r: r, pid: pid, step: step, why: stopNone, kill: nil}
	stop, done := r.cfg.Stop, ctx.Done()

	for {
		select {
		case err := <-waited:
			return result(err, w.why, timeout)
		case <-deadline.C:
			w.interrupt(stopTimeout)
		case <-w.kill:
			r.killGroup(pid, syscall.SIGKILL)
		case <-stop:
			stop = nil

			w.interrupt(stopSignal)
		case <-done:
			done = nil

			r.killGroup(pid, syscall.SIGKILL)
		case <-r.events:
			if r.isLost() {
				r.killGroup(pid, syscall.SIGKILL)
			} else if r.isCanceled() {
				w.interrupt(stopCanceled)
			}
		}
	}
}

// result returns the end of a step from the error of its wait.
func result(err error, why stopKind, timeout time.Duration) stepResult {
	code := 0

	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return stepResult{exitCode: -1, reason: "the launcher lost the process of the step"}
		}

		code = exit.ExitCode()
		if why == stopNone {
			code = signalCode(exit, code)
		}
	}

	switch why {
	case stopTimeout:
		return stepResult{exitCode: code, reason: fmt.Sprintf("the step did not end in %v", timeout)}
	case stopCanceled:
		return stepResult{exitCode: code, reason: "the job was canceled"}
	case stopSignal:
		return stepResult{exitCode: code, reason: "the launcher got a stop signal"}
	case stopNone:
		return stepResult{exitCode: code, reason: ""}
	default:
		return stepResult{exitCode: code, reason: "the launcher stopped the step"}
	}
}

// grace returns the grace period of the step after SIGINT.
func (r *phaseRun) grace(step *protocol.Step) time.Duration {
	if r.cfg.Grace != nil {
		return r.cfg.Grace(step.ChangesResources)
	}

	if step.ChangesResources {
		return runner.GraceChanges
	}

	return runner.GraceOther
}

// readSize is the size of one read of the output of a step.
const readSize = 32 << 10

// pump reads the output of a step from r until its end and gives it to the
// masker. The end of the pipe, also when the launcher closed it, is no
// error. After a failed Mask it reads on and drops the output, so that the
// step never waits on a full pipe; it returns the first error.
func pump(r io.Reader, log launcher.Masker) error {
	buf := make([]byte, readSize)

	var maskErr error

	for {
		n, err := r.Read(buf)
		if n > 0 && maskErr == nil {
			if mErr := log.Mask(buf[:n]); mErr != nil {
				maskErr = fmt.Errorf("mask the output: %w", mErr)
			}
		}

		switch {
		case err == nil:
		case errors.Is(err, io.EOF), errors.Is(err, os.ErrClosed):
			return maskErr
		default:
			return errors.Join(maskErr, fmt.Errorf("read the output: %w", err))
		}
	}
}
