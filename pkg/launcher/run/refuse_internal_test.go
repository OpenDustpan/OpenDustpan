package run

import (
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestRefuseStepAfterALostClaim sets the lost state of a run directly and
// calls refuseStep, with no fake server and no renewal loop, so the order of
// the events is fixed. A step whose claim is lost before its start is
// refused; the same step on a run that holds its claim is not.
func TestRefuseStepAfterALostClaim(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		lost    bool
		refused bool
		reason  string
	}{
		{name: "the claim is lost", lost: true, refused: true, reason: claimLostReason},
		{name: "the claim is held", lost: false, refused: false, reason: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var (
				cfg  Config
				step protocol.Step
				sess session.Session
			)

			step.Name, step.Role, step.Args = "hook", string(job.RoleHook), []string{"true"}

			sess.Assignment = assignmentOf("job-1", "plan")
			sess.Assignment.Steps = []protocol.Step{step}
			r := &phaseRun{
				cfg:             &cfg,
				variables:       nil,
				log:             slog.New(slog.DiscardHandler),
				mask:            nil,
				sess:            &sess,
				profile:         "",
				claim:           "",
				store:           nil,
				audit:           nil,
				processIdent:    nil,
				members:         nil,
				kill:            nil,
				now:             guardClock,
				claimKey:        nil,
				sys:             nil,
				sweep:           processGroupSweeperValue(),
				sweepInitErr:    nil,
				sweepFailure:    "",
				helperBound:     0,
				start:           nil,
				startWait:       nil,
				startLimitValue: 0,
				mu:              sync.Mutex{},
				lost:            false,
				canceled:        false,
				logStateStopped: false,
				signalErr:       nil,
				phaseEnd:        time.Time{},
				events:          make(chan struct{}, 1),
				changed:         nil,
				checkout:        "",
				home:            "",
				tmp:             "",
				codeDir:         "",
				codeNotes:       nil,
				inputFailure:    "",
				identity:        stepIdentity{user: nil, self: testOwner(t), exe: childExe},
				stepRoot:        "",
				stepDirPath:     "",
				helperDenials:   nil,
				gitRefusals:     nil,
				stepRootDir:     nil,
				stepDirInfo:     nil,
				procFS:          nil,
				sandboxErr:      nil,
				clock:           stillClock,
				leaseEnds:       time.Hour,
				lease:           time.Hour,
				renewSent:       time.Time{},
				endWork:         nil,
				beganChange:     false,
				taken:           false,
				resourcesLeft:   nil,
				profileMasks:    nil,
				masksLost:       false,
			}

			if tt.lost {
				r.markLost()
			}

			res, refused := r.refuseStep(&step, nil)
			if refused != tt.refused || res.reason != tt.reason {
				t.Fatalf("refuseStep = %+v, %t; want refused %t with reason %q", res, refused, tt.refused, tt.reason)
			}

			if refused && res.exitCode != -1 {
				t.Fatalf("refuseStep exit code = %d, want -1 for a step that does not start", res.exitCode)
			}
		})
	}
}

// TestExecStepRefusesAnotherCredential gives a command with another
// credential straight to the check before the start. Each hostile command is
// refused with exit code -1, the reason of the spec in the step log and one
// refusal record, and the command does not start.
//
// Removal test: make refuseCredential return false, and the hostile rows are
// not refused, so the start would run.
func TestExecStepRefusesAnotherCredential(t *testing.T) {
	t.Parallel()

	step := &launcher.StepUser{UID: 3000, GID: 3000}
	cred := func(uid, gid uint32, groups []uint32, noSet bool) *syscall.Credential {
		return &syscall.Credential{Uid: uid, Gid: gid, Groups: groups, NoSetGroups: noSet}
	}

	const (
		stepReason = "the step command does not run as the step user 3000:3000."
		selfReason = "the step command does not run as the user of the launcher."
	)

	tests := []struct {
		name   string
		user   *launcher.StepUser
		noAttr bool
		cred   *syscall.Credential
		reason string
	}{
		{"no process attributes", step, true, nil, stepReason},
		{"a nil credential", step, false, nil, stepReason},
		{"user 0", step, false, cred(0, 3000, []uint32{}, false), stepReason},
		{"group 0", step, false, cred(3000, 0, []uint32{}, false), stepReason},
		{"another user", step, false, cred(3001, 3000, []uint32{}, false), stepReason},
		{"a group list", step, false, cred(3000, 3000, []uint32{0}, false), stepReason},
		{"no set of the groups", step, false, cred(3000, 3000, []uint32{}, true), stepReason},
		{"the step user", step, false, cred(3000, 3000, []uint32{}, false), ""},
		{"a credential with no step user", nil, false, cred(0, 0, []uint32{}, false), selfReason},
		{"no credential with no step user", nil, false, nil, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var attr *syscall.SysProcAttr
			if !tt.noAttr {
				attr = new(syscall.SysProcAttr)
				attr.Credential = tt.cred
			}

			idcCheckRefusal(t, tt.user, attr, tt.reason)
		})
	}
}

// idcCheckRefusal gives a command with attr to the check before the start of
// a run with the step user u. It expects a refusal with reason, or no
// refusal for an empty reason, and a command that did not start.
func idcCheckRefusal(t *testing.T, u *launcher.StepUser, attr *syscall.SysProcAttr, reason string) {
	t.Helper()

	audit := &guardAudit{mu: sync.Mutex{}, calls: nil}
	r := idcRun(audit, stepIdentity{user: u, self: launcher.Owner{UID: 2000, GID: 2000}, exe: childExe})

	var logged []byte

	log := launcher.NewMasker(func(p []byte) error {
		logged = append(logged, p...)

		return nil
	})

	cmd := &exec.Cmd{
		Path: "/bin/true", Args: []string{"/bin/true"}, Env: nil, Dir: "", Stdin: nil, Stdout: nil,
		Stderr: nil, ExtraFiles: nil, SysProcAttr: attr, Process: nil, ProcessState: nil, Err: nil,
		Cancel: nil, WaitDelay: 0,
	}

	res, refused := r.refuseCredential(t.Context(), "hook", cmd, log)
	if err := log.Close(); err != nil {
		t.Fatalf("close the log: %v", err)
	}

	if refused != (reason != "") || cmd.Process != nil {
		t.Fatalf("refused = %t, started %t; want refused %t and no start", refused, cmd.Process != nil, reason != "")
	}

	if !refused {
		if len(audit.calls) != 0 {
			t.Fatalf("refusal records = %q, want none", audit.calls)
		}

		return
	}

	if res.exitCode != -1 || res.reason != reason {
		t.Fatalf("result = %+v, want exit code -1 and reason %q", res, reason)
	}

	if !strings.Contains(string(logged), reason) {
		t.Errorf("step log %q, want the reason %q", logged, reason)
	}

	if len(audit.calls) != 1 || !strings.HasSuffix(audit.calls[0], " hook "+reason) {
		t.Errorf("refusal records = %q, want one with the reason", audit.calls)
	}
}

// idcRun returns a phase run with the audit sink and the identity, and no
// server.
func idcRun(audit StepAudit, id stepIdentity) *phaseRun {
	var cfg Config

	return &phaseRun{
		clock:           stillClock,
		leaseEnds:       time.Hour,
		lease:           time.Hour,
		cfg:             &cfg,
		variables:       nil,
		log:             slog.New(slog.DiscardHandler),
		mask:            nil,
		sess:            nil,
		profile:         "",
		profileMasks:    nil,
		masksLost:       false,
		claim:           "claim-1",
		changed:         nil,
		store:           nil,
		audit:           audit,
		processIdent:    nil,
		members:         nil,
		kill:            nil,
		now:             guardClock,
		claimKey:        nil,
		sys:             nil,
		sweep:           processGroupSweeperValue(),
		sweepInitErr:    nil,
		sweepFailure:    "",
		helperBound:     0,
		start:           nil,
		startWait:       nil,
		startLimitValue: 0,
		mu:              sync.Mutex{},
		lost:            false,
		canceled:        false,
		logStateStopped: false,
		signalErr:       nil,
		phaseEnd:        time.Time{},
		renewSent:       time.Time{},
		beganChange:     false,
		taken:           false,
		endWork:         nil,
		events:          make(chan struct{}, 1),
		checkout:        "",
		home:            "",
		tmp:             "",
		codeDir:         "",
		codeNotes:       nil,
		inputFailure:    "",
		identity:        id,
		stepRoot:        "",
		stepDirPath:     "",
		helperDenials:   nil,
		gitRefusals:     nil,
		stepRootDir:     nil,
		stepDirInfo:     nil,
		procFS:          nil,
		sandboxErr:      nil,
		resourcesLeft:   nil,
	}
}
