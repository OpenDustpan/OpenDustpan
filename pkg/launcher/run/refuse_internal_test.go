package run

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// recordingAudit is the test double of StepAudit of the internal tests.
type recordingAudit struct {
	mu    sync.Mutex
	steps []string
}

func (a *recordingAudit) RecordStepRefusal(_ context.Context, _, step, _ string) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.steps = append(a.steps, step)

	return nil
}

// guardRun returns a run with an open session of the claim job-1 and the
// handoff token handoff, and its audit.
func guardRun(handoff string) (*phaseRun, *recordingAudit) {
	audit := &recordingAudit{mu: sync.Mutex{}, steps: nil}

	cfg := new(Config)
	cfg.Handoff, cfg.Audit = handoff, audit

	sess := new(session.Session)
	sess.Assignment.Job, sess.Assignment.Phase = "job-1", "plan"

	return &phaseRun{
		cfg: cfg, log: slog.New(slog.DiscardHandler), sess: sess, profile: "", mu: sync.Mutex{},
		lost: false, canceled: false, events: make(chan struct{}, 1), checkout: "", home: "", tmp: "",
		steps: nil,
	}, audit
}

// TestAuthorizeClaimAtUseDenies sends each hostile case straight to the
// claim check, as if the server answered and every other check passed.
func TestAuthorizeClaimAtUseDenies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		handoff string
		noSess  bool
		lost    bool
		step    string
		where   string
	}{
		{name: "lost claim", handoff: "token", noSess: false, lost: true, step: "build", where: "stream"},
		{name: "no session", handoff: "token", noSess: true, lost: false, step: "build", where: "open"},
		{name: "no handoff token", handoff: "", noSess: false, lost: false, step: "build", where: "exit"},
		{name: "hostile step name", handoff: "token", noSess: false, lost: false, step: "../build", where: "open"},
		{name: "unknown use point", handoff: "token", noSess: false, lost: false, step: "build", where: "read"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, _ := guardRun(tt.handoff)
			if tt.noSess {
				r.sess = nil
			}

			if tt.lost {
				r.markLost()
			}

			if err := r.authorizeClaimAtUse(t.Context(), tt.step, tt.where); !errors.Is(err, session.ErrClaimLost) {
				t.Fatalf("authorizeClaimAtUse = %v, want ErrClaimLost", err)
			}
		})
	}

	r, _ := guardRun("token")
	for _, where := range []string{"open", "stream", "exit"} {
		if err := r.authorizeClaimAtUse(t.Context(), "build", where); err != nil {
			t.Errorf("authorizeClaimAtUse(%s) of a held claim = %v, want nil", where, err)
		}
	}
}

// TestStepUsePointsCheckTheClaim calls open, stream and exit of a step on a
// run whose handoff token cannot own the claim. The session has no client,
// so a call that skips the claim check fails the test: no step process
// starts and no request leaves the launcher. Each refusal has an audit
// entry.
func TestStepUsePointsCheckTheClaim(t *testing.T) {
	t.Parallel()

	t.Run("open", func(t *testing.T) {
		t.Parallel()

		marker := filepath.Join(t.TempDir(), "started")
		r, audit := guardRun("")

		var step protocol.Step

		step.Name, step.Role, step.Args = "build", string(job.RoleHook), []string{"touch", marker}

		started := false
		res, _ := r.StartStep(t.Context(), &step, func(int) error {
			started = true

			return nil
		})

		if res.reason != claimLostReason || res.exitCode != -1 || !r.isLost() {
			t.Fatalf("StartStep = %+v, want the claim lost and no exit code", res)
		}

		if _, err := os.Stat(marker); err == nil || started {
			t.Fatal("the step started with a token that cannot own the claim")
		}

		wantAudit(t, audit)
	})

	t.Run("stream", func(t *testing.T) {
		t.Parallel()

		r, audit := guardRun("")
		if err := r.streamChunk(t.Context(), "build")(0, []byte("x")); !errors.Is(err, session.ErrClaimLost) {
			t.Fatalf("stream = %v, want ErrClaimLost", err)
		}

		wantAudit(t, audit)
	})

	t.Run("exit", func(t *testing.T) {
		t.Parallel()

		r, audit := guardRun("")

		var end protocol.StepEnd

		if err := r.ReportExit(t.Context(), "build", end); !errors.Is(err, session.ErrClaimLost) {
			t.Fatalf("ReportExit = %v, want ErrClaimLost", err)
		}

		wantAudit(t, audit)
	})
}

// wantAudit checks that audit holds one refusal of the step build.
func wantAudit(t *testing.T, audit *recordingAudit) {
	t.Helper()

	audit.mu.Lock()
	defer audit.mu.Unlock()

	if len(audit.steps) != 1 || audit.steps[0] != "build" {
		t.Fatalf("audit = %v, want one refusal of build", audit.steps)
	}
}

// TestRecordStepRefusalNeedsAClaim checks that a refusal with no claim or a
// hostile step name writes no ambiguous audit entry.
func TestRecordStepRefusalNeedsAClaim(t *testing.T) {
	t.Parallel()

	r, audit := guardRun("token")
	r.sess.Assignment.Job = ""
	r.recordStepRefusal(t.Context(), "build", "refused")

	r2, audit2 := guardRun("token")
	r2.recordStepRefusal(t.Context(), "../build", "refused")

	for _, a := range []*recordingAudit{audit, audit2} {
		if len(a.steps) != 0 {
			t.Fatalf("audit = %v, want no entry with no claim or a hostile step", a.steps)
		}
	}

	r3, audit3 := guardRun("token")
	r3.recordStepRefusal(t.Context(), "build", "refused")
	wantAudit(t, audit3)
}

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
			)

			step.Name, step.Role, step.Args = "hook", string(job.RoleHook), []string{"true"}

			r := &phaseRun{
				cfg: &cfg, log: slog.New(slog.DiscardHandler), sess: nil, profile: "", mu: sync.Mutex{},
				lost: false, canceled: false, events: make(chan struct{}, 1), checkout: "", home: "", tmp: "",
				steps: nil,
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
