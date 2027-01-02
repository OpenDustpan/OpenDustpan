package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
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
	// unstored is the recovery file fact of a changing step, or nil when the
	// step left no new file.
	unstored *protocol.UnstoredState
}

// pumpWait is the longest wait for the end of the output of a step after
// its process group ended. A process that left the group can hold the pipe
// open; the launcher then closes its end.
const pumpWait = 5 * time.Second

// startWait is the longest wait for the start of a step and its local state.
const startWait = 10 * time.Second

// signalExitBase is the base of the exit code of a process that a signal
// ended: 128 plus the signal number.
const signalExitBase = 128

// Errors of the local state of a step.
var (
	// errLogNotStored reports a step whose log the server did not store.
	errLogNotStored = errors.New("the log of the step could not be stored")
	// errStepState reports a step whose local state the launcher could not
	// read or store.
	errStepState = errors.New("the local step state could not be stored")
	// errProcessStartUnknown reports a process whose start identity the
	// launcher cannot tell.
	errProcessStartUnknown = errors.New("the start identity of the process is unknown")
)

// runStep runs the step from its local state: a new step starts, and a step
// with a stored state resumes. A step never starts twice.
func (r *phaseRun) runStep(ctx context.Context, step *protocol.Step) stepResult {
	// Defense in depth: the server checks the names of the steps that it
	// stores, and the session client checks the name of each path; this
	// check stays so that a hostile name never reaches a path or a message.
	if !job.ValidStepName(step.Name) {
		r.logRefusal(ctx, r.refuse(ctx, step.Name, "the step name is not valid"))

		return stepResult{exitCode: -1, reason: "the step name is not valid", unstored: nil}
	}

	st, err := r.store.Load(step.Name)
	switch {
	case err == nil:
		if step.Role == string(job.RoleTool) && len(r.sess.Assignment.Profiles) > 0 {
			r.masksLost = true
		}

		return r.resumeStep(ctx, step, st)
	case errors.Is(err, os.ErrNotExist):
		return r.freshStep(ctx, step)
	default:
		r.log.WarnContext(ctx, "read the local step state", slog.String("step", step.Name), slog.Any("error", err))
		// Fail closed: a state that the launcher cannot read may hold a
		// running step, so the refusal has an audit record.
		r.logRefusal(ctx, r.refuse(ctx, step.Name, errStepState.Error()))

		return stepResult{exitCode: -1, reason: errStepState.Error(), unstored: nil}
	}
}

// resumeStep ends an orphan step after a restart and reports the stored
// state once. It never starts the step again.
func (r *phaseRun) resumeStep(ctx context.Context, step *protocol.Step, st StepState) stepResult {
	switch st.State {
	case stepDone:
		if st.Reported {
			return stepResult{exitCode: st.ExitCode, reason: st.Reason, unstored: st.UnstoredState}
		}

		return r.reportStored(ctx, step, st)
	case stepStarting:
		// A starting state names no process: the launcher wrote it before
		// the start, so a process may exist without a stored identity. The
		// launcher cannot name that process group, so it fails closed
		// instead of a second start or a silent keep-alive of the group.
		r.logRefusal(ctx, r.refuse(ctx, step.Name, startUnknownReason))

		return stepResult{exitCode: -1, reason: startUnknownReason, unstored: nil}
	case stepRunning:
		if err := r.endStored(ctx, step.Name, &st); err != nil {
			// Fail closed: the launcher could not end the process group, or could
			// not store the end, so it must not report the step as ended.
			reason := errStepState.Error()
			if !errors.Is(err, errStepState) {
				r.log.ErrorContext(
					ctx, "end the process group of the step", slog.String("step", step.Name), slog.Any("error", err),
				)
				reason = orphanUnknownReason(step.Name, r.store.Path(step.Name))
			}

			r.logRefusal(ctx, r.refuse(ctx, step.Name, reason))

			return stepResult{exitCode: -1, reason: reason, unstored: nil}
		}

		return r.reportStored(ctx, step, st)
	default:
		r.logRefusal(ctx, r.refuse(ctx, step.Name, errStepState.Error()))

		return stepResult{exitCode: -1, reason: errStepState.Error(), unstored: nil}
	}
}

// endStored ends the process group of the step that an earlier launcher left
// running, and stores the end of the step in st. An error that wraps errStepState
// says that the group ended and the launcher could not store the end.
func (r *phaseRun) endStored(ctx context.Context, name string, st *StepState) error {
	if err := r.endOrphan(ctx, st); err != nil {
		return err
	}

	st.State = stepDone
	st.ExitCode = -1
	st.FinishedAt = r.now().UTC().Format(time.RFC3339Nano)

	if st.Reason == "" {
		st.Reason = "the launcher restarted while the step ran"
	}

	// The report must name the state that the launcher keeps: a state that it
	// cannot store would make a second restart report another code.
	if err := r.store.Store(name, *st); err != nil {
		return fmt.Errorf("%w: %w", errStepState, err)
	}

	return nil
}

// freshStep records the begin of the step, runs it, sends its log and
// records its end.
func (r *phaseRun) freshStep(ctx context.Context, step *protocol.Step) stepResult {
	return r.freshStepWith(ctx, step, r.execStep)
}

// refuseUnstarted records the begin and the end of a step that must not start,
// with exit code -1 and reason in its log and in its refusal record. A step
// with a stored state was already reported, so it gets no second end.
func (r *phaseRun) refuseUnstarted(ctx context.Context, step *protocol.Step, reason string) {
	if _, err := r.store.Load(step.Name); err == nil {
		return
	}

	r.freshStepWith(ctx, step, func(ctx context.Context, step *protocol.Step, log launcher.Masker) stepResult {
		r.logRefusal(ctx, r.refuse(ctx, step.Name, reason))
		r.note(log, reason)

		return stepResult{exitCode: -1, reason: reason, unstored: nil}
	})
}

// freshStepWith is freshStep with run in place of the start of the process.
func (r *phaseRun) freshStepWith(
	ctx context.Context, step *protocol.Step,
	run func(ctx context.Context, step *protocol.Step, log launcher.Masker) stepResult,
) stepResult {
	if err := r.authorizeClaimAtUse(r.claim); err != nil {
		r.markLost()
		r.logRefusal(ctx, r.refuse(ctx, step.Name, claimLostReason))

		return stepResult{exitCode: -1, reason: claimLostReason, unstored: nil}
	}

	logs := newLogSink(ctx, r, step.Name)
	masker := launcher.NewMasker(logs.add)

	// Defense in depth: a handoff token has at most launcher.MaxHandoff
	// bytes, so the masker holds it; this check stays so that a step whose
	// secrets the masker cannot hold never starts.
	if err := masker.Add([]byte(r.cfg.Handoff)); err != nil {
		return stepResult{exitCode: -1, reason: "the launcher cannot mask the secrets of the step", unstored: nil}
	}

	for _, secret := range r.profileMasks {
		if err := masker.Add(secret); err != nil {
			return stepResult{
				exitCode: -1,
				reason:   "the launcher cannot mask the secrets of the profile",
				unstored: nil,
			}
		}
	}

	if err := r.maskVariables(masker); err != nil {
		return stepResult{exitCode: -1, reason: "the launcher cannot mask the run variables", unstored: nil}
	}

	// The mark comes before the call: the server can record the begin, and its
	// answer can get lost.
	if step.ChangesResources {
		r.set(func() { r.beganChange = true })
	}

	if err := r.retry(ctx, func() error { return r.sess.BeginStep(ctx, step.Name) }); err != nil {
		return r.beginFailed(err)
	}

	st := newStartingState(step.Name, r.now())
	if err := r.store.Store(step.Name, st); err != nil {
		r.logRefusal(ctx, r.refuse(ctx, step.Name, err.Error()))

		return stepResult{exitCode: -1, reason: errStepState.Error(), unstored: nil}
	}

	// The persist callback records only the log values: onStart moves the
	// state to running together with the pid, and a chunk can reach the
	// sink before that store. A running state needs a positive pid, so the
	// callback must not make that transition on its own.
	logs.persist = func(seq, chunks int, sum string) error {
		return r.updateStepState(step.Name, func(cur *StepState) error {
			cur.NextLogSeq = seq
			cur.LogChunks = chunks
			cur.LogSHA256 = sum

			return nil
		})
	}

	stopFlush := logs.flushEvery(r.flushEvery())
	res := run(ctx, step, masker)

	if err := masker.Close(); err != nil {
		r.log.WarnContext(ctx, "close the log of the step", slog.String("step", step.Name), slog.Any("error", err))
	}

	stopFlush()
	logs.flush()

	logErr := logs.errValue()
	res = r.finishStep(ctx, step, &stepFinish{state: st, res: res, logs: logs, logErr: logErr})

	return res
}

// newStartingState returns the state of the step name that starts at started,
// before its process exists.
func newStartingState(name string, started time.Time) StepState {
	return StepState{
		Name:          name,
		State:         stepStarting,
		ExitCode:      -1,
		Reason:        "",
		StartedAt:     started.UTC().Format(time.RFC3339Nano),
		FinishedAt:    "",
		NextLogSeq:    0,
		LogChunks:     0,
		LogSHA256:     "",
		LogNotStore:   false,
		Pid:           0,
		PidStart:      "",
		BootID:        "",
		Sid:           0,
		Reported:      false,
		CleanupMode:   "",
		SweepFailure:  "",
		UnstoredState: nil,
	}
}

// stepFinish is the end of a step, before the launcher stores and reports it.
type stepFinish struct {
	state  StepState
	res    stepResult
	logs   *logSink
	logErr error
}

// finishStep stores the done state of the step and reports it, unless the
// claim is lost.
func (r *phaseRun) finishStep(ctx context.Context, step *protocol.Step, end *stepFinish) stepResult {
	res := end.res

	// The launcher kills a step whose claim is lost, so such an end is no
	// failure that the step may have.
	if r.isLost() && res.exitCode != 0 && res.reason == "" {
		res.reason = claimLostReason
	}

	if end.logErr != nil && res.reason == "" {
		res.reason = end.logErr.Error()
	}

	st := end.state
	st.State = stepDone
	st.ExitCode = res.exitCode
	st.Reason = res.reason
	st.FinishedAt = r.now().UTC().Format(time.RFC3339Nano)
	st.NextLogSeq = end.logs.chunks
	st.LogChunks = end.logs.chunks
	st.LogSHA256 = end.logs.sum()
	st.LogNotStore = end.logErr != nil
	st.CleanupMode = r.sweep.mode
	st.SweepFailure = r.takeSweepFailure()
	st.UnstoredState = res.unstored

	// The report must name the state that the launcher keeps: a state that it
	// cannot store would make a restart report another code, so the step
	// stops here with no report.
	if err := r.store.Store(step.Name, st); err != nil {
		r.logRefusal(ctx, r.refuse(ctx, step.Name, errStepState.Error()))

		return stepResult{exitCode: res.exitCode, reason: errStepState.Error(), unstored: res.unstored}
	}

	if r.isLost() {
		return res
	}

	return r.reportStored(ctx, step, st)
}

// reportStored reports the stored end of a step once, then marks it as
// reported in the local state.
func (r *phaseRun) reportStored(ctx context.Context, step *protocol.Step, st StepState) stepResult {
	if err := r.authorizeClaimAtUse(r.claim); err != nil {
		r.markLost()
		r.logRefusal(ctx, r.refuse(ctx, step.Name, claimLostReason))

		return stepResult{exitCode: -1, reason: claimLostReason, unstored: nil}
	}

	end := protocol.StepEnd{
		ExitCode: st.ExitCode, StartedAt: parseTime(st.StartedAt), FinishedAt: parseTime(st.FinishedAt),
		LogChunks: st.LogChunks, LogSHA256: st.LogSHA256,
		CleanupMode: st.CleanupMode, SweepFailure: st.SweepFailure, RunAs: r.identity.runAs(),
		HelperDenials: r.takeHelperDenials(), GitRefusals: r.takeGitRefusals(),
	}

	if err := r.retryReport(ctx, func() error { return r.sess.EndStep(ctx, step.Name, end) }); err != nil {
		return r.callFailed("record the end of the step", err)
	}

	st.Reported = true
	if err := r.store.Store(step.Name, st); err != nil {
		r.log.WarnContext(ctx, "store the local step state", slog.String("step", step.Name), slog.Any("error", err))
	}

	if st.LogNotStore && st.Reason == "" {
		st.Reason = errLogNotStored.Error()
	}

	return stepResult{exitCode: st.ExitCode, reason: st.Reason, unstored: st.UnstoredState}
}

// parseTime reads a stored time; a missing or bad time is the zero time.
func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}

	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}

	return t
}

// authorizeClaimAtUse checks that the session still names the claim that the
// step writes under.
//
// Defense in depth: ClaimKey returns an empty key with its error, so the
// key == "" check denies an error on its own; the err term stays so that a
// future ClaimKey that returns a key with an error cannot pass the check.
func (r *phaseRun) authorizeClaimAtUse(claim string) error {
	key, err := r.claimKey()
	if err != nil || key == "" || key != claim {
		return errClaimLostAtUse
	}

	return nil
}

// errClaimLostAtUse is the error of a step whose claim check fails.
var errClaimLostAtUse = errors.New("the claim of the step is lost")

// CheckStepArgs checks the argument bounds of a step: at most job.MaxArgs
// arguments, at most job.MaxArgsBytes bytes in all, and no NUL byte. The
// program form and the empty list are the checks of CheckCommand.
//
// Defense in depth: the settings write and the job intake check the same
// bounds when the server stores a step; this check stays so that an
// assignment from another release never starts an argument list that the
// server would refuse.
func CheckStepArgs(args []string) error {
	if len(args) > job.MaxArgs {
		return fmt.Errorf("%w: the step needs 1 to %d arguments, got %d", ErrStepRefused, job.MaxArgs, len(args))
	}

	total := 0

	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return fmt.Errorf("%w: an argument of the step holds a NUL byte", ErrStepRefused)
		}

		total += len(a)
	}

	if total > job.MaxArgsBytes {
		return fmt.Errorf("%w: the arguments of the step have %d bytes, above %d", ErrStepRefused, total,
			job.MaxArgsBytes)
	}

	return nil
}

// updateStepState reads the state of the step, changes it through change,
// and stores it. The read and the write are one call of the store, so that
// the start of the step and its log sink cannot lose each other's change.
func (r *phaseRun) updateStepState(name string, change func(*StepState) error) error {
	return r.store.modify(name, change)
}

// onStart stores the identity of the process that just started. It fails
// when the launcher cannot read or store that identity.
func (r *phaseRun) onStart(name string, pid int) error {
	ident, err := r.processIdent(pid)
	if err != nil {
		return fmt.Errorf("%w: read the start identity: %w", errStepState, err)
	}

	// The step starts in its own session, so it leads its session and its
	// group. Fail closed: a step that does not is refused, and the caller
	// ends its group.
	//
	// Defense in depth: the start attributes make the step a session leader;
	// this check stays so that a changed start path cannot store an identity
	// that endOrphan cannot judge.
	if ident.session != pid || ident.group != pid {
		return fmt.Errorf(
			"%w: pid %d leads group %d and session %d, not its own", errStepState, pid, ident.group, ident.session,
		)
	}

	err = r.updateStepState(name, func(st *StepState) error {
		st.State = stepRunning
		st.Pid = pid
		st.PidStart = ident.bootID + ":" + ident.start
		st.BootID = ident.bootID
		st.Sid = ident.session

		return nil
	})
	if err != nil {
		return fmt.Errorf("%w: %w", errStepState, err)
	}

	return nil
}

// startResult is the end of a start attempt: the process ID when the process
// started, and the error of the start or of the local state.
type startResult struct {
	pid int
	err error
}

// waitStarted starts cmd, stores the identity of the process, and kills the
// process and its group at once when the identity cannot be stored, the
// process is not the leader of its session, or the start is too slow. The
// process ID comes from the start goroutine, so the caller never reads a pid
// that the goroutine is still writing.
//
// A claim that ends during the start also kills the process, before its identity
// is stored: the write to the disk can take longer than the rest of the lease.
func (r *phaseRun) waitStarted(name string, cmd *exec.Cmd) error {
	started := make(chan startResult, 1)
	running := make(chan int, 1)

	go func() {
		if err := r.startCmd(cmd); err != nil {
			started <- startResult{pid: 0, err: err}

			return
		}

		pid := cmd.Process.Pid
		running <- pid
		started <- startResult{pid: pid, err: r.onStart(name, pid)}
	}()

	timeout, stop := r.startChannel()
	defer stop()

	lost := time.NewTicker(leaseCheckEvery)
	defer lost.Stop()

	w := startWaiter{r: r, pid: 0, refused: nil}

	for {
		select {
		case pid := <-running:
			w.runs(pid)
		case <-lost.C:
			w.checkLost()
		case <-timeout:
			// The ticker sends the signal again.
			timeout = nil

			w.refuse(fmt.Errorf("%w: the step did not start in %v", errStepState, r.startLimit()))
		case res := <-started:
			return w.end(res)
		}
	}
}

// startWaiter is the wait for one process start.
type startWaiter struct {
	r *phaseRun
	// pid is the process, or 0 before it runs. The caller has not reaped it.
	pid int
	// refused is the first reason to end the process.
	refused error
}

// refuse keeps the first refusal err, and kills the process when it runs.
func (w *startWaiter) refuse(err error) {
	if w.refused == nil {
		w.refused = err
	}

	if w.pid > 0 {
		w.r.endRefused(w.pid)
	}
}

// runs records that the process pid runs, and kills it after a refusal.
func (w *startWaiter) runs(pid int) {
	w.pid = pid

	if w.refused != nil {
		w.refuse(w.refused)
	}
}

// checkLost refuses the start when the claim is lost, and sends the signal of an
// earlier refusal again.
func (w *startWaiter) checkLost() {
	if w.refused != nil || w.r.isLost() {
		w.refuse(fmt.Errorf("%w: %s", ErrStepRefused, claimLostReason))
	}
}

// end returns the result of the start, and kills a process that is refused.
func (w *startWaiter) end(res startResult) error {
	err := errors.Join(w.refused, res.err)
	if err != nil && res.pid > 0 {
		w.r.endRefused(res.pid)
	}

	return err
}

// startCmd starts the process of cmd. A test replaces it.
func (r *phaseRun) startCmd(cmd *exec.Cmd) error {
	if r.start != nil {
		return r.start(cmd)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start the program of the step: %w", err)
	}

	return nil
}

// startChannel returns the channel that ends the wait for a start, and the
// function that stops its timer.
func (r *phaseRun) startChannel() (<-chan time.Time, func()) {
	if r.startWait != nil {
		return r.startWait(), func() {}
	}

	t := time.NewTimer(r.startLimit())

	return t.C, func() { t.Stop() }
}

// startLimit returns the longest wait for the start of a step.
func (r *phaseRun) startLimit() time.Duration {
	if r.startLimitValue > 0 {
		return r.startLimitValue
	}

	return startWait
}

// endOrphan ends the process group of a step that ran before a restart. It
// fails closed: it returns an error when it cannot scan the process groups,
// cannot decide, or cannot signal, and the caller must then not store the
// step as ended.
//
// A step starts in its own session, so the step leader has the same number as
// its session and its group. The kernel gives that number to no new process
// while the leader, or any member of its session or group, runs. That is all
// that the kernel gives: when the leader and every member have ended, the
// number is free, and a new process can take it, call setsid and fork.
//
// The launcher therefore signals the group only while the leader runs. With
// the same boot, a live process with the stored pid and the stored start
// time is the leader of the step, and its group ends. A live process with
// the stored pid and another start time is a new process, and no signal goes
// out.
//
// When the stored leader has ended, the launcher sends no signal. It scans
// the group, judges each member, writes an audit record and a log line that
// name the step and the reason, and returns no error. This launcher release
// runs no sweep, so the processes that are left run until an operator ends
// them on the host.
//
// Known limits:
//   - A process that a step leaves in no session and no group of the step is
//     not found. A setpgid inside the session, a second setsid and the
//     descendants of such a process are not reached by the group signal. This
//     release runs no sweep, so an operator ends them on the host.
//   - Between the check of the leader and the signal, the leader and every
//     member can end and a new process can take the number. The window is
//     the time of two system calls, and the launcher cannot close it.
func (r *phaseRun) endOrphan(ctx context.Context, st *StepState) error {
	if st.Pid <= 0 || st.BootID == "" || st.PidStart == "" || st.Sid != st.Pid {
		return fmt.Errorf("%w: the step has no process identity", ErrStepState)
	}

	leaderStart, ok := startTimeIn(st.PidStart)
	if !ok {
		return fmt.Errorf("%w: the step has no valid process start", ErrStepState)
	}

	leader, err := r.processIdent(st.Pid)
	if err == nil {
		return r.endLiveLeader(st, leader)
	}

	if !processGone(err) {
		return fmt.Errorf("read the identity of pid %d: %w", st.Pid, err)
	}

	return r.endLeaderless(ctx, st, leaderStart)
}

// endLiveLeader decides for a stored pid that runs.
func (r *phaseRun) endLiveLeader(st *StepState, leader processIdentity) error {
	if leader.bootID != st.BootID || leader.bootID+":"+leader.start != st.PidStart {
		// Another boot or another start time: a new process has this pid.
		return nil
	}

	// Defense in depth: the start time says that the process is the leader
	// of the step; this check stays so that a process that is not a group
	// leader never makes the launcher signal the group of its number.
	if leader.group != st.Pid || leader.session != st.Sid {
		return fmt.Errorf(
			"%w: pid %d leads group %d and session %d, not its own", ErrStepState, st.Pid, leader.group, leader.session,
		)
	}

	return r.killGroup(st.Pid, syscall.SIGKILL)
}

// memberVerdict is the decision about one member of the group of an orphan
// step.
type memberVerdict int

const (
	// memberOfStep is a member that the launcher judged to belong to the step.
	memberOfStep memberVerdict = iota
	// memberEnded is a member that ended during the scan: it is no member.
	memberEnded
	// memberOther is a process that proves that the group is not the group of
	// the step, so the launcher sends no signal and returns no error.
	memberOther
)

// leaderGoneLog is the text of the log line that the launcher writes when the
// stored leader of a step has ended.
const leaderGoneLog = "the leader of the step has ended; the launcher sent no signal and runs no sweep, so end the processes of its session on the host"

// leaderGoneReason is the reason that the launcher records when the stored
// leader of a step has ended. The launcher sends no signal then: the number
// of the group may belong to a new process.
func leaderGoneReason(step string, members int) string {
	return fmt.Sprintf(
		"the launcher restarted while step %q ran, and the leader of the step has ended; "+
			"the launcher sent no signal, %d process(es) of its session may still run, "+
			"and this launcher release runs no sweep, so end them on the host",
		step, members,
	)
}

// endLeaderless handles a stored pid that has ended. It sends no signal. It
// judges each member of the group, so that the record names the number of
// processes that belong to the step, then writes the audit record and the
// log line.
func (r *phaseRun) endLeaderless(ctx context.Context, st *StepState, leaderStart uint64) error {
	members, err := r.members(st.Pid)
	if err != nil {
		return fmt.Errorf("scan the process group of the step: %w", err)
	}

	found := 0

	for _, pid := range members {
		verdict, err := r.judgeMember(st, leaderStart, pid)
		if err != nil {
			return err
		}

		if verdict == memberOther {
			// The group is not the group of the step. Nothing of the step
			// is in it.
			found = 0

			break
		}

		if verdict == memberOfStep {
			found++
		}
	}

	reason := leaderGoneReason(st.Name, found)
	r.log.WarnContext(
		ctx, leaderGoneLog,
		slog.String("step", st.Name), slog.Int("members", found),
	)

	// Fail closed: a record that the launcher cannot write fails the end of
	// the orphan, so the state stays running and the launcher does not
	// report the step as ended with no record of the process that may run.
	return r.refuse(ctx, st.Name, reason)
}

// judgeMember decides whether the process pid, listed as a member of the
// group of the stored step, belongs to the step. It returns an error for a
// member that proves a group that the launcher cannot judge.
func (r *phaseRun) judgeMember(st *StepState, leaderStart uint64, pid int) (memberVerdict, error) {
	// A member with the stored pid is a process that runs with the pid of
	// the leader that ended: the pid is in use again, so the group is not
	// the group of the step. No signal goes out.
	//
	// Defense in depth: the session and the start time checks below do not
	// rely on this check, and it does not rely on them.
	if pid == st.Pid {
		return memberOther, nil
	}

	ident, err := r.processIdent(pid)
	if err != nil {
		// A member that ended during the scan is not a member.
		if processGone(err) {
			return memberEnded, nil
		}

		return memberOther, fmt.Errorf("read the identity of pid %d: %w", pid, err)
	}

	if ident.bootID != st.BootID {
		return memberOther, nil
	}

	// Defense in depth: the scan lists the members of the group, and a
	// member can leave the group before it is read; this check stays so that
	// the launcher never signals a group that holds a process that is not in
	// it.
	if ident.group != st.Pid {
		return memberOther, fmt.Errorf(
			"%w: pid %d is in group %d, not group %d of the step", ErrStepState, pid, ident.group, st.Pid,
		)
	}

	// The second fact: a member of another session is not a process of the
	// step, so the group number belongs to an unrelated group.
	//
	// Defense in depth: the start time check below does not rely on this
	// check, and this check does not rely on it.
	if ident.session != st.Sid {
		return memberOther, fmt.Errorf("%w: pid %d of group %d is in session %d, not session %d of the step",
			ErrStepState, pid, st.Pid, ident.session, st.Sid)
	}

	start, ok := parseStartTime(ident.start)
	if !ok || start < leaderStart {
		return memberOther, fmt.Errorf(
			"%w: pid %d of group %d started before the leader of the step", ErrStepState, pid, st.Pid,
		)
	}

	return memberOfStep, nil
}

// procGroupMembers returns the members of the process group pgid from /proc.
func procGroupMembers(pgid int) ([]int, error) {
	root, err := os.OpenRoot("/proc")
	if err != nil {
		return nil, fmt.Errorf("open /proc: %w", err)
	}

	members, scanErr := scanGroupMembers(root, pgid)

	closeErr := root.Close()
	if scanErr != nil {
		return nil, scanErr
	}

	if closeErr != nil {
		return nil, fmt.Errorf("close /proc: %w", closeErr)
	}

	return members, nil
}

// refuse writes the audit record of a refused step. It returns the error of
// a refusal that it cannot record. Fail closed: a caller that ignores the
// return still sees the error in the log.
func (r *phaseRun) refuse(ctx context.Context, step, reason string) error {
	// Defense in depth: Run refuses a nil audit before a step; this check
	// stays so that an internal caller cannot record a refusal with no sink
	// and cannot panic on the nil.
	if r.audit == nil {
		return fmt.Errorf("%w: the refusal of step %q has no audit sink", errStepState, step)
	}

	if err := r.audit.RecordStepRefusal(ctx, r.claim, step, reason); err != nil {
		return fmt.Errorf("%w: record the refusal of step %q: %w", errStepState, step, err)
	}

	return nil
}

// logRefusal writes the error of a refusal that could not be recorded.
func (r *phaseRun) logRefusal(ctx context.Context, err error) {
	if err == nil {
		return
	}

	r.log.ErrorContext(ctx, "record the refusal of a step", slog.Any("error", err))
}

// beginFailed returns the reason of a step whose begin the server did not
// record. When a cancel, a stop signal or a lost claim ended the retries of
// the call, that is the reason.
func (r *phaseRun) beginFailed(err error) stepResult {
	if why := r.endReason(); why != "" && errors.Is(err, session.ErrUnavailable) {
		return stepResult{exitCode: -1, reason: why, unstored: nil}
	}

	return r.callFailed("record the begin of the step", err)
}

// callFailed records a lost claim, or returns the reason of a failed call.
func (r *phaseRun) callFailed(what string, err error) stepResult {
	if errors.Is(err, session.ErrClaimLost) {
		r.markLost()

		return stepResult{exitCode: -1, reason: claimLostReason, unstored: nil}
	}

	r.log.Warn("a call of the step failed", slog.String("call", what), slog.Any("error", err))

	return stepResult{exitCode: -1, reason: "the server did not " + what, unstored: nil}
}

// flushEvery returns the longest wait of output before it is sent.
func (r *phaseRun) flushEvery() time.Duration {
	if r.cfg.FlushEvery > 0 {
		return r.cfg.FlushEvery
	}

	return DefaultFlushEvery
}

// claimLostReason is the reason of a step whose claim is lost: the renewal
// loop recorded the loss, and the launcher reports nothing more, except the
// result of a phase that changes resources.
const claimLostReason = "the claim is lost"

// orphanUnknownReason is the reason of a running step whose process group the
// launcher could not end after a restart. It names the step, its state file
// and the one action of the operator. The name is a valid step name, so it
// holds no hostile text.
func orphanUnknownReason(step, stateFile string) string {
	return fmt.Sprintf(
		"the launcher restarted while step %q ran and could not end its process group; "+
			"if no process of step %q runs, delete %q and start the launcher again",
		step, step, stateFile,
	)
}

// startUnknownReason is the reason of a step that was still starting when
// the launcher restarted: the state file holds no process identity, so the
// launcher cannot end the process group of that step.
const startUnknownReason = "the launcher restarted while the step started and cannot end its process group"

// prepareToolFiles returns only paths. Register every secret before returning
// the variables so a step cannot use the files if the log masker is full.
func prepareToolFiles(
	creds *protocol.CredentialsResponse, id stepIdentity, stepDir string, log launcher.Masker,
) ([]string, error) {
	// Mask each secret before the launcher writes it: a step that starts
	// after a failed mask would show the secret in its log.
	if err := log.Add([]byte(creds.Token)); err != nil {
		return nil, fmt.Errorf("mask the job token: %w", err)
	}

	for _, file := range creds.Files {
		if err := log.Add(file.Content); err != nil {
			return nil, fmt.Errorf("mask credential file %q: %w", file.Name, err)
		}
	}

	for i, secret := range creds.Secrets {
		// The error names the place only, because the text is a secret.
		if err := log.Add(secret); err != nil {
			return nil, fmt.Errorf("mask secret %d of the profile: %w", i, err)
		}
	}

	lines, err := writeProfileFiles(creds.Files, id, stepDir)
	if err != nil {
		return nil, err
	}

	return lines, nil
}

// refuseStep returns the fail-closed result of a step that this release must
// not start, and whether the step is refused. It starts no process.
func (r *phaseRun) refuseStep(step *protocol.Step, log launcher.Masker) (stepResult, bool) {
	if result, refused := r.refuseProfileStep(step, log); refused {
		return result, true
	}

	if err := r.checkOutputs(step); err != nil {
		r.note(log, err.Error())

		return stepResult{exitCode: -1, reason: err.Error(), unstored: nil}, true
	}

	if reason := r.endReason(); reason != "" {
		return stepResult{exitCode: -1, reason: reason, unstored: nil}, true
	}

	return stepResult{exitCode: 0, reason: "", unstored: nil}, false
}

// endReason returns why no step may start now: a lost claim, a cancel or a stop
// signal. It returns an empty text when a step may start.
func (r *phaseRun) endReason() string {
	// Defense in depth: the renewal loop records a lost claim, and the wait
	// loop kills the process group of a step that runs; this check stays so
	// that a step whose claim is lost before its start never starts a
	// process.
	if r.isLost() {
		return claimLostReason
	}

	// Defense in depth: watchLease records the end of the lease too, once each
	// second; this check stays so that no step starts in that second, for
	// example when the machine was suspended.
	if r.leaseEnded() {
		r.markLost()

		return claimLostReason
	}

	// Defense in depth: the renewal loop records a cancel, and the wait loop
	// interrupts a step that runs; this check stays so that a canceled step
	// never starts a process.
	if r.isCanceled() {
		return canceledReason
	}

	// Defense in depth: the wait loop interrupts a step that runs at a stop
	// signal; this check stays so that a step after a stop never starts a
	// process.
	if r.isStopped() {
		return stopReason
	}

	return ""
}

// isStopped reports whether the platform stops the launcher.
func (r *phaseRun) isStopped() bool {
	select {
	case <-r.cfg.Stop:
		return true
	default:
		return false
	}
}

// refuseProfileStep refuses a step whose profile this launcher cannot deliver, and
// one whose log cannot hide the secrets of a profile.
func (r *phaseRun) refuseProfileStep(step *protocol.Step, log launcher.Masker) (stepResult, bool) {
	// A server of an older release sets this name for a profile that it does
	// not deliver, so the step fails closed before its program starts.
	if step.Role == string(job.RoleTool) && r.profile != "" {
		// The profile name comes from the assignment, so it may hold CR or
		// LF: remove both before the name goes into the reason and the log.
		name := strings.NewReplacer("\r", "", "\n", "").Replace(r.profile)
		reason := fmt.Sprintf("this launcher release cannot deliver the credentials of profile %q", name)
		r.note(log, reason)

		return stepResult{exitCode: -1, reason: reason, unstored: nil}, true
	}

	// A tool step gets the secrets again, and its log hides them. Another step after a
	// restart has no secrets to hide, and a tool can have left them in a file.
	if step.Role != string(job.RoleTool) && r.masksLost && len(r.profileMasks) == 0 {
		reason := "the launcher restarted after a step with a profile, so it cannot hide the secrets of the profile " +
			"in the log of this step"
		r.note(log, reason)

		return stepResult{exitCode: -1, reason: reason, unstored: nil}, true
	}

	return stepResult{exitCode: 0, reason: "", unstored: nil}, false
}

// execStep runs one step and, for a changing step, watches and uploads its
// recovery file errored.tfstate. The baseline comes before any process of the
// step starts and the upload runs after all of them ended.
func (r *phaseRun) execStep(ctx context.Context, step *protocol.Step, log launcher.Masker) stepResult {
	watch := r.beginRecovery(step)
	res, ran := r.execStepProcess(ctx, step, log)
	if watch != nil && ran {
		res.unstored = r.finishRecovery(ctx, step, log, watch)
	}

	return res
}

// execStepProcess starts the process of the step and waits for its end, its
// timeout, a cancel, a lost claim or a stop. The output goes to log. It reports
// whether it started a process of the step.
func (r *phaseRun) execStepProcess(ctx context.Context, step *protocol.Step, log launcher.Masker) (stepResult, bool) {
	// On Linux, a failed subreaper call refuses the step: there is no
	// fallback mode.
	if r.sweepInitErr != nil {
		return r.refuseSweepStart(ctx, step, log), false
	}

	r.note(log, cleanupLine(r.sweep.mode))

	for _, text := range r.codeNotes {
		r.note(log, text)
	}

	r.codeNotes = nil

	if res, refused := r.refuseStep(step, log); refused {
		return res, false
	}

	if res, refused := r.refusePlan(ctx, step, log); refused {
		return res, false
	}

	cmd, err := r.command(step)
	if err != nil {
		r.logRefusal(ctx, r.refuse(ctx, step.Name, err.Error()))
		r.note(log, err.Error())

		return stepResult{exitCode: -1, reason: err.Error(), unstored: nil}, false
	}

	if res, refused := r.refuseCredential(ctx, step.Name, cmd, log); refused {
		return res, false
	}

	// A tool step gets its credentials through the helper socket and its
	// credential files. Any other step gets none: no socket is made for it.
	tool, res, failed := r.startToolHelper(ctx, step, cmd, log)
	if failed {
		return res, false
	}

	started := time.Now()
	res, ran := r.execStarted(ctx, step, cmd, log, nil)

	// A program that lists the resources or writes an output is a part of this step, so
	// it gets only the time that the step has left. The list needs the credentials of
	// the step, so it runs before the helper closes.
	ended := *step
	ended.Timeout = protocol.FromStd(stepTimeout(step) - time.Since(started))
	res = r.closeToolHelper(ctx, step, tool, r.countAfter(ctx, &ended, cmd, log, res))
	ended.Timeout = protocol.FromStd(stepTimeout(step) - time.Since(started))

	return r.storePlan(ctx, &ended, log, res), ran
}

// startRefusal checks the claim and phase before a process starts.
func (r *phaseRun) startRefusal(ctx context.Context, step *protocol.Step, log launcher.Masker) string {
	// Defense in depth: refuseStep and refusePlan check the claim too, and the
	// wait loop ends a step that runs; this check stays because the launcher
	// gets the credentials of the step after them, and the claim can end there.
	// It comes before the limit: with both, the cancel is the reason.
	if reason := r.endReason(); reason != "" {
		return reason
	}

	// Defense in depth: runSteps checks the limit before it begins the step. This check
	// stays because the calls after that one can take time: the begin of the step with its
	// retries, the local state and the credentials. It does not rely on the first check.
	if r.phaseEnded() {
		reason := phaseLimitReason(r.sess.Assignment.TimeLimit.Std())
		r.logRefusal(ctx, r.refuse(ctx, step.Name, reason))
		r.note(log, reason)

		return reason
	}

	return ""
}

// execStarted starts the process of the step with its command and waits for
// its end. The output of the process goes to the log. With keep, the standard
// output goes to keep and the error output is dropped, so that neither reaches
// the log.
func (r *phaseRun) execStarted(
	ctx context.Context, step *protocol.Step, cmd *exec.Cmd, log launcher.Masker, keep *keptOutput,
) (stepResult, bool) {
	if reason := r.startRefusal(ctx, step, log); reason != "" {
		return stepResult{exitCode: -1, reason: reason, unstored: nil}, false
	}

	// Defense in depth: checkOutputs refuses display before this point.
	// Recheck here so that a missed refusal cannot send JSON to the log.
	if err := r.sess.Assignment.CheckStepDisplay(step); err != nil {
		return stepResult{exitCode: -1, reason: err.Error(), unstored: nil}, false
	}
	if len(step.Outputs) == 1 && step.Outputs[0].StandardOutput {
		return r.capturePreview(ctx, step, cmd, log)
	}

	cmd.Stderr = nil
	return r.execPiped(ctx, step, cmd, log, keep)
}

func (r *phaseRun) execPiped(
	ctx context.Context, step *protocol.Step, cmd *exec.Cmd, log launcher.Masker, keep *keptOutput,
) (stepResult, bool) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return stepResult{
			exitCode: -1, reason: "the launcher could not make the pipe of the output", unstored: nil,
		}, false
	}

	cmd.Stdout = pw

	read := func() error { return pump(pr, log) }

	if keep == nil {
		cmd.Stderr = pw
	} else {
		read = func() error { return keep.readFrom(pr) }
	}

	if res, failed := r.startProcess(step.Name, cmd, log, pr, pw); failed {
		ran := cmd.Process != nil
		// Pid 0 sends no signal: the call only reads the failed signals of
		// the refused start, if any.
		res = r.endGroup(ctx, step.Name, 0, res)

		// A refused start can come after the exec: the program of the step ran
		// and can have left a process in another session before the launcher
		// killed it. The process is reaped, so the sweep runs here too.
		if cmd.Process != nil {
			res = r.sweepStep(ctx, step, log, res)
		}

		return res, ran
	}

	// A process that started as another user than the step identity ends with
	// its group.
	if err := r.identity.checkStarted(cmd.Process.Pid, r.procFS); err != nil {
		return r.failStarted(ctx, &startedStep{step: step, cmd: cmd, log: log, pr: pr, pw: pw}, err), true
	}

	// The launcher keeps only the read end: the output ends when every
	// process of the step closed the write end.
	r.closeFile(pw)

	return r.endStep(ctx, &startedStep{step: step, cmd: cmd, log: log, pr: pr, pw: pw}, read), true
}

// refuseCredential refuses a step whose command does not run as the step
// identity, before the start. It writes the refusal record and the reason to
// the step log, and returns the result of the refused step. It returns false
// for a command with the credential of the identity.
func (r *phaseRun) refuseCredential(
	ctx context.Context, step string, cmd *exec.Cmd, log launcher.Masker,
) (stepResult, bool) {
	var cred *syscall.Credential
	if cmd.SysProcAttr != nil {
		cred = cmd.SysProcAttr.Credential
	}

	// Defense in depth: command takes the credential from the identity, and the
	// kernel sets it at the start; this check stays so that a changed command
	// never starts a step as another user than the identity.
	if r.identity.credentialMatches(cred) {
		return stepResult{exitCode: 0, reason: "", unstored: nil}, false
	}

	reason := "the step command does not run as the user of the launcher."
	if r.identity.hasStepUser() {
		o := r.identity.owner()
		reason = fmt.Sprintf("the step command does not run as the step user %d:%d.", o.UID, o.GID)
	}

	r.logRefusal(ctx, r.refuse(ctx, step, reason))
	r.note(log, reason)

	return stepResult{exitCode: -1, reason: reason, unstored: nil}, true
}

// startedStep is a step whose process started: the step, the process, its log
// and the two ends of its output pipe.
type startedStep struct {
	step *protocol.Step
	cmd  *exec.Cmd
	log  launcher.Masker
	pr   *os.File
	pw   *os.File
}

// failStarted ends a step whose process has another user, group or group list
// than the step identity. It kills the group through the kill path of the
// identity, reaps the process after the kill, and fails the phase closed.
func (r *phaseRun) failStarted(ctx context.Context, st *startedStep, cause error) stepResult {
	step, cmd, log, pr, pw := st.step, st.cmd, st.log, st.pr, st.pw

	r.signalGroup(cmd.Process.Pid, syscall.SIGKILL)
	groupErr := r.takeSignalErr()

	if waitErr := cmd.Wait(); waitErr != nil {
		r.log.WarnContext(ctx, "reap a step with another credential", slog.Any("error", waitErr))
	}

	r.closeFile(pw)
	r.closeFile(pr)
	r.setSandboxErr(cause)

	if groupErr != nil {
		return r.signalFailed(ctx, step.Name, groupErr)
	}

	reason := ErrStepCredential.Error()
	r.log.WarnContext(ctx, "the started process has another credential", slog.String("step", step.Name),
		slog.Any("error", cause))
	r.note(log, reason)

	return stepResult{exitCode: -1, reason: reason, unstored: nil}
}

// endStep waits for the end of a running step, ends its group, reaps it,
// sweeps and waits for the end of its output, which read reads.
func (r *phaseRun) endStep(ctx context.Context, st *startedStep, read func() error) stepResult {
	step, cmd, log, pr := st.step, st.cmd, st.log, st.pr
	pumped := make(chan struct{})

	go func() {
		defer close(pumped)

		if pumpErr := read(); pumpErr != nil {
			r.log.WarnContext(
				ctx,
				"read the output of the step",
				slog.String("step", step.Name),
				slog.Any("error", pumpErr),
			)
		}
	}()

	why, timeout := r.wait(ctx, cmd, step)

	// The process group ends with the step, also the processes that the step
	// left running. The launcher kills the group before it reaps the step
	// process: the zombie keeps the process ID, so the group number cannot
	// name another group before the kill.
	groupErr := r.killEndGroup(cmd.Process.Pid)
	bounded, waitErr := r.waitCommand(cmd)

	res := result(waitErr, why, timeout)

	switch {
	case bounded:
		res = r.signalFailed(
			ctx,
			step.Name,
			fmt.Errorf("%w: the step command did not end after SIGKILL", errHelperBound),
		)
	case groupErr != nil:
		res = r.signalFailed(ctx, step.Name, groupErr)
	default:
		// The step ended and its group ended.
	}

	// The sweep runs after the group kill and before the wait for the output
	// pipe, so that a process that holds the pipe cannot delay the end of the
	// step.
	res = r.sweepStep(ctx, step, log, res)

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

// endGroup kills the process group of a step that ended. A signal that failed
// for another reason than an empty group ends the step closed, with a record.
func (r *phaseRun) endGroup(ctx context.Context, step string, pid int, res stepResult) stepResult {
	if err := r.killEndGroup(pid); err != nil {
		return r.signalFailed(ctx, step, err)
	}

	return res
}

// killEndGroup sends SIGKILL to the process group of a step that ended and
// returns the first failed signal of the step, if any.
func (r *phaseRun) killEndGroup(pid int) error {
	r.signalGroup(pid, syscall.SIGKILL)

	return r.takeSignalErr()
}

// startProcess starts the process of the step and stores its identity. It
// kills the group at once when the identity cannot be stored. It returns the
// result of a start that failed.
func (r *phaseRun) startProcess(
	name string, cmd *exec.Cmd, log launcher.Masker, pr, pw *os.File,
) (stepResult, bool) {
	err := r.waitStarted(name, cmd)
	if err == nil {
		return stepResult{exitCode: 0, reason: "", unstored: nil}, false
	}

	r.closeFile(pr)
	r.closeFile(pw)

	if cmd.Process != nil {
		if waitErr := cmd.Wait(); waitErr != nil {
			r.log.Warn("reap the process of a step that did not start", slog.Any("error", waitErr))
		}
	}

	if errors.Is(err, errStepState) {
		r.note(log, errStepState.Error())

		return stepResult{exitCode: -1, reason: errStepState.Error(), unstored: nil}, true
	}

	r.note(log, "the program of the step did not start")

	return stepResult{exitCode: -1, reason: "the program of the step did not start", unstored: nil}, true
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

// killGroup sends sig to the process group of the step whose first process
// is pid. A group with no process left is not an error. Any other failure
// is returned and written to the log: the caller must end the step closed.
func (r *phaseRun) killGroup(pid int, sig syscall.Signal) error {
	// With a step user, the launcher has no capability to signal a process of
	// that user, so the step child does it. An empty group is success.
	if r.identity.hasStepUser() && pid > 1 {
		if err := r.identity.signalGroup(pid, sig); err != nil {
			r.log.Warn("signal a step", slog.Int("pid", pid), slog.Any("error", err))

			return err
		}

		return nil
	}

	return r.send(-pid, pid, sig, "signal the process group of a step")
}

// killProcess sends sig to the process pid only. The caller must hold the
// process: the pid must not be free for reuse.
func (r *phaseRun) killProcess(pid int, sig syscall.Signal) error {
	// With a step user, the launcher cannot signal the process, and the step
	// child signals a group only. The started process leads its own group, so
	// the group kill that comes with this call reaches it.
	if r.identity.hasStepUser() {
		return nil
	}

	return r.send(pid, pid, sig, "signal the process of a step")
}

// send sends sig to target, which is pid or -pid. ESRCH is not an error.
func (r *phaseRun) send(target, pid int, sig syscall.Signal, what string) error {
	// Defense in depth: every caller checks the pid; this check stays so
	// that a caller never makes the launcher signal its own process group
	// (target 0) or every process that it may signal (target -1: pid 1 gives
	// the target -pid).
	if pid <= 1 {
		r.log.Warn("refuse to signal a process that is not above 1", slog.String("target", what), slog.Int("pid", pid))

		return nil
	}

	kill := syscall.Kill
	if r.kill != nil {
		kill = r.kill
	}

	err := kill(target, sig)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}

	r.log.Warn("signal a step", slog.String("target", what), slog.Int("pid", pid), slog.Any("error", err))

	return fmt.Errorf("%s %d: %w", what, pid, err)
}

// signalGroup sends sig to the process group of a running step. A failure
// other than an empty group is kept for takeSignalErr.
func (r *phaseRun) signalGroup(pid int, sig syscall.Signal) {
	if err := r.killGroup(pid, sig); err != nil {
		r.noteSignalErr(err)
	}
}

// endRefused ends a process that the launcher refuses: the process and its
// group. The process gets its own signal because a process that is not the
// leader of its group is not in the group of its number, so the group
// signal cannot reach it. The launcher has not reaped the process yet, so
// the pid cannot name another process.
func (r *phaseRun) endRefused(pid int) {
	r.signalGroup(pid, syscall.SIGKILL)

	if err := r.killProcess(pid, syscall.SIGKILL); err != nil {
		r.noteSignalErr(err)
	}
}

// noteSignalErr keeps the first failed signal of the step.
func (r *phaseRun) noteSignalErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.signalErr == nil {
		r.signalErr = err
	}
}

// takeSignalErr returns the failed signal of the step, if any, and clears it.
func (r *phaseRun) takeSignalErr() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	err := r.signalErr
	r.signalErr = nil

	return err
}

// signalFailedReason is the reason of a step that the launcher could not
// signal.
const signalFailedReason = "the launcher could not signal the process group of the step"

// signalFailed ends a step closed after a signal failed: it writes the
// audit record and returns the result of the step. A signal of the step child
// for a step user also gives its error in the reason, and keeps a failure of
// the sandbox, so the launcher ends with launcher.ExitSandbox.
func (r *phaseRun) signalFailed(ctx context.Context, step string, err error) stepResult {
	r.log.ErrorContext(ctx, "signal a step", slog.String("step", step), slog.Any("error", err))

	reason := signalFailedReason
	if errors.Is(err, ErrStepSignal) {
		reason = fmt.Sprintf("%s: %s.", signalFailedReason, r.sandboxDetail(err, ErrStepSignal))
		r.setSandboxErr(err)
	}

	r.logRefusal(ctx, r.refuse(ctx, step, reason))

	if errors.Is(err, errHelperBound) {
		r.noteHelperFailure(ctx, step)
	}

	return stepResult{exitCode: -1, reason: reason, unstored: nil}
}

// noteHelperFailure keeps the reason helper for the step end and writes the
// audit record of it.
func (r *phaseRun) noteHelperFailure(ctx context.Context, step string) {
	r.noteSweepFailure(protocol.SweepFailureHelper)

	if err := r.audit.RecordSweepFailure(ctx, r.claim, step, string(protocol.SweepFailureHelper)); err != nil {
		r.log.WarnContext(ctx, "record the failed helper", slog.Any("error", err))
	}
}

// waitCommand reaps the step command after the group kill. It stops at the
// bound: a command that does not end after SIGKILL leaves a stuck wait, and
// the step then fails closed with the reason helper. The goroutine of the wait
// ends when the command ends.
func (r *phaseRun) waitCommand(cmd *exec.Cmd) (bool, error) {
	done := make(chan error, 1)

	go func() { done <- cmd.Wait() }()

	t := time.NewTimer(r.helperBound)
	defer t.Stop()

	select {
	case err := <-done:
		return false, err
	case <-t.C:
		return true, nil
	}
}

// sandboxDetail returns the text of err after its sentinel, with the path of
// the step root removed, so that a reason never holds the name of the step
// root.
func (r *phaseRun) sandboxDetail(err, sentinel error) string {
	text := strings.TrimPrefix(err.Error(), sentinel.Error()+": ")
	if r.stepRoot != "" {
		text = strings.ReplaceAll(text, r.stepRoot, "the step root")
	}

	return strings.TrimSuffix(text, ".")
}

// stopKind is why the launcher stops a step.
type stopKind int

const (
	stopNone stopKind = iota
	stopTimeout
	// stopPhaseLimit is the stop of a step at the time limit of its phase.
	stopPhaseLimit
	stopCanceled
	stopSignal
	// stopLogState is the stop of a step whose next log sequence the launcher
	// could not store. A later chunk could repeat a sequence after a
	// restart, so the step ends here.
	stopLogState
	// stopLostProcess is the end of a step whose end the launcher could not
	// wait for.
	stopLostProcess
)

// waiter is the state of the wait for one step.
type waiter struct {
	r    *phaseRun
	cmd  *exec.Cmd
	step *protocol.Step
	why  stopKind
	// kill is the time of the next SIGKILL.
	kill <-chan time.Time
	// killing is true after the first SIGKILL.
	killing bool
}

// killNow sends SIGKILL to the process group, and again after killEvery until
// the process ends: one signal can fail. The caller has not reaped the process,
// so its number cannot name another group.
func (w *waiter) killNow() {
	w.killing = true
	w.r.signalGroup(w.cmd.Process.Pid, syscall.SIGKILL)
	w.kill = time.After(killEvery)
}

// interrupt sends SIGINT to the process group once, for the reason k, and
// arms SIGKILL after the grace period.
func (w *waiter) interrupt(k stopKind) {
	// A step that the launcher kills gets no grace period.
	if w.why != stopNone || w.killing {
		return
	}

	w.why = k
	w.r.signalGroup(w.cmd.Process.Pid, syscall.SIGINT)
	w.kill = time.After(w.r.grace(w.step))
}

// stopNow kills the process group at once, for the reason k, and records the
// reason in the result of the step.
func (w *waiter) stopNow(k stopKind) {
	if w.why != stopNone {
		return
	}

	w.why = k
	w.killNow()
}

// onEvent applies the state that the renewal or the log sink recorded: a
// lost claim and an unstored log sequence kill the group at once, and a
// cancel interrupts it.
func (w *waiter) onEvent() {
	switch {
	case w.r.isLost():
		w.killNow()
	case w.r.isLogStateStopped():
		w.stopNow(stopLogState)
	case w.r.isCanceled():
		w.interrupt(stopCanceled)
	default:
		// The event named no stop.
	}
}

// stepTimeout returns the timeout of step.
func stepTimeout(step *protocol.Step) time.Duration {
	if t := step.Timeout.Std(); t > 0 {
		return t
	}

	return job.DefaultStepTimeout
}

// wait waits for the end of the process of the step, and leaves the process
// unreaped: the caller kills the group first, then reaps. At the timeout, a
// cancel or a stop, it sends SIGINT to the process group, and SIGKILL after
// the grace period. On a lost claim it sends SIGKILL at once. It returns the
// reason of the stop and the time limit that the reason names: the timeout of
// the step, or the limit of the phase when that limit ends first.
func (r *phaseRun) wait(ctx context.Context, cmd *exec.Cmd, step *protocol.Step) (stopKind, time.Duration) {
	ended := make(chan error, 1)

	go func() { ended <- r.sys.waitEnd(cmd.Process.Pid) }()

	timeout := stepTimeout(step)

	wait, onTimeout := timeout, stopTimeout

	if !r.phaseEnd.IsZero() {
		if rest := time.Until(r.phaseEnd); rest < timeout {
			wait, onTimeout, timeout = rest, stopPhaseLimit, r.sess.Assignment.TimeLimit.Std()
		}
	}

	deadline := time.NewTimer(wait)
	defer deadline.Stop()

	w := &waiter{r: r, cmd: cmd, step: step, why: stopNone, kill: nil, killing: false}
	stop, done := r.cfg.Stop, ctx.Done()

	for {
		select {
		case err := <-ended:
			if err != nil {
				// Fail closed: the launcher cannot tell when the step ends, so
				// it ends the group now and reports a lost process.
				r.log.WarnContext(ctx, "wait for the end of a step", slog.Any("error", err))
				r.signalGroup(cmd.Process.Pid, syscall.SIGKILL)

				return stopLostProcess, timeout
			}

			return w.why, timeout
		case <-deadline.C:
			w.interrupt(onTimeout)
		case <-w.kill:
			w.killNow()
		case <-stop:
			stop = nil

			w.interrupt(stopSignal)
		case <-done:
			done = nil

			w.killNow()
		case <-r.events:
			w.onEvent()
		}
	}
}

// timeoutReason starts the reason of a step that did not end in its time.
const timeoutReason = "the step did not end in"

// exitCodeOf returns the exit code of a step from the error of its wait. It returns false
// when the error does not tell how the process ended.
func exitCodeOf(err error) (int, bool) {
	if err == nil {
		return 0, true
	}

	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return 0, false
	}

	if status, isStatus := exit.Sys().(syscall.WaitStatus); isStatus && status.Signaled() {
		return signalExitBase + int(status.Signal()), true
	}

	return exit.ExitCode(), true
}

// result returns the end of a step from the error of its wait.
func result(err error, why stopKind, timeout time.Duration) stepResult {
	code, known := exitCodeOf(err)
	if !known {
		return stepResult{exitCode: -1, reason: "the launcher lost the process of the step", unstored: nil}
	}

	switch why {
	case stopTimeout:
		return stepResult{exitCode: code, reason: fmt.Sprintf("%s %v", timeoutReason, timeout), unstored: nil}
	case stopPhaseLimit:
		return stepResult{exitCode: code, reason: phaseLimitReason(timeout), unstored: nil}
	case stopCanceled:
		return stepResult{exitCode: code, reason: canceledReason, unstored: nil}
	case stopSignal:
		return stepResult{exitCode: code, reason: stopReason, unstored: nil}
	case stopLogState:
		return stepResult{exitCode: code, reason: errStepState.Error(), unstored: nil}
	case stopLostProcess:
		return stepResult{exitCode: -1, reason: "the launcher lost the process of the step", unstored: nil}
	case stopNone:
		return stepResult{exitCode: code, reason: "", unstored: nil}
	default:
		return stepResult{exitCode: code, reason: "the launcher stopped the step", unstored: nil}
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

// takeSweepFailure returns the reason of the failed sweep of the step that
// just ended, and clears it. The steps of a phase run one after the other, so
// one field holds it.
func (r *phaseRun) takeSweepFailure() protocol.SweepFailure {
	r.mu.Lock()
	defer r.mu.Unlock()

	f := r.sweepFailure
	r.sweepFailure = protocol.SweepFailureNone

	return f
}

// sweepFailed reports whether a sweep of the running step failed. It keeps the reason
// for the step end.
func (r *phaseRun) sweepFailed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.sweepFailure != protocol.SweepFailureNone
}

// noteSweepFailure keeps the reason of a failed sweep for the step end.
func (r *phaseRun) noteSweepFailure(f protocol.SweepFailure) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.sweepFailure = f
}

// sweepStep ends the processes that the step left, with a record for each,
// and proves it with a new scan of /proc. A failed sweep fails the step: the
// phase finishes failed, and no next step starts.
func (r *phaseRun) sweepStep(ctx context.Context, step *protocol.Step, log launcher.Masker, res stepResult) stepResult {
	// The sweep must run after a cancel or the end of the context: those are the
	// moments when a step leaves a process behind. It has its own bound of 64
	// rounds and 5 seconds, so a detached context cannot make it hang.
	ctx = context.WithoutCancel(ctx)

	out, err := r.sweep.sweep(ctx)

	for _, k := range out.Kills {
		r.note(log, fmt.Sprintf("the process sweep ended process %d (%s).", k.PID, k.Comm))

		if rerr := r.audit.RecordSweepKill(ctx, r.claim, step.Name, k); rerr != nil {
			r.log.WarnContext(ctx, "record a process that the sweep ended", slog.Any("error", rerr))
		}
	}

	if err == nil {
		return res
	}

	failure := out.Failure
	if failure == protocol.SweepFailureNone {
		// The sweep stopped for a reason that has no value of its own, for
		// example the end of the context. A step that no scan proved clean
		// fails closed with the reason proc.
		failure = protocol.SweepFailureProc
	}

	detail := out.Detail
	if detail == "" {
		detail = err.Error()
	}

	r.log.WarnContext(ctx, "the process sweep failed", slog.String("step", step.Name), slog.Any("error", err))
	r.note(log, detail+".")
	r.noteSweepFailure(failure)

	if rerr := r.audit.RecordSweepFailure(ctx, r.claim, step.Name, string(failure)); rerr != nil {
		r.log.WarnContext(ctx, "record the failed sweep", slog.Any("error", rerr))
	}

	if res.reason == "" {
		res.reason = detail
	}

	return res
}

// refuseSweepStart ends a step that the launcher refuses to start, because
// it could not set the child subreaper flag. The step end carries the reason.
func (r *phaseRun) refuseSweepStart(ctx context.Context, step *protocol.Step, log launcher.Masker) stepResult {
	reason := fmt.Sprintf("the launcher could not set the child subreaper flag: %v.", r.sweepInitErr)

	r.note(log, reason)
	r.noteSweepFailure(protocol.SweepFailureSubreaper)

	if err := r.audit.RecordSweepFailure(ctx, r.claim, step.Name, string(protocol.SweepFailureSubreaper)); err != nil {
		r.log.WarnContext(ctx, "record the refused start", slog.Any("error", err))
	}

	return stepResult{exitCode: -1, reason: reason, unstored: nil}
}
