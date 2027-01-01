package run

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher/internal/checkout"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errWork is an error of the work on a source.
var errWork = errors.New("the work failed")

// sourcePhase returns a phase with an empty checkout.
func sourcePhase(t *testing.T) *phaseRun {
	t.Helper()

	r := new(phaseRun)
	r.cfg = new(Config)
	r.cfg.WorkDir = t.TempDir()
	r.log = slog.New(slog.DiscardHandler)
	r.clock, r.leaseEnds = stillClock, time.Hour
	r.checkout = filepath.Join(r.cfg.WorkDir, "checkout")

	if err := os.Mkdir(r.checkout, 0o700); err != nil {
		t.Fatal(err)
	}

	return r
}

// TestStopEndsTheSource proves that a stop ends the context of the work with no other
// event, for example a renewal.
func TestStopEndsTheSource(t *testing.T) {
	t.Parallel()

	r := sourcePhase(t)

	synctest.Test(t, func(t *testing.T) {
		stop := make(chan struct{})
		r.cfg.Stop = stop

		work, end := r.interruptible(t.Context())
		defer end()

		// The watcher waits now, so only the stop can wake it.
		synctest.Wait()

		if work.Err() != nil {
			t.Fatal("the work ended before the stop")
		}

		close(stop)
		synctest.Wait()

		if work.Err() == nil {
			t.Error("the work goes on after the stop")
		}
	})
}

// TestEndSource proves that a stop that comes after the last read of the context still
// refuses the source, and that an unproven end of a checkout stays in the error.
func TestEndSource(t *testing.T) {
	t.Parallel()

	r := sourcePhase(t)

	if err := r.endSource(t.Context(), nil); err != nil {
		t.Errorf("no stop = %v, want no error", err)
	}

	if err := r.endSource(t.Context(), errWork); !errors.Is(err, errWork) {
		t.Errorf("a failure = %v, want its error", err)
	}

	r.canceled = true

	if err := r.endSource(t.Context(), nil); !errors.Is(err, errSourceStopped) {
		t.Errorf("a cancel after the work = %v, want errSourceStopped", err)
	}

	if _, err := os.Stat(r.checkout); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the checkout after a late cancel: %v, want none", err)
	}

	err := r.endSource(t.Context(), errCheckoutStuck)
	if !errors.Is(err, errSourceStopped) || !errors.Is(err, errCheckoutStuck) {
		t.Errorf("a cancel of a stuck checkout = %v, want both errors", err)
	}
}

// TestCodePath proves that the join with the directory of the code location makes no path
// valid: a path that is not valid stays as it is.
func TestCodePath(t *testing.T) {
	t.Parallel()

	r := sourcePhase(t)
	r.codeDir = "infra"

	for path, want := range map[string]string{
		"tfplan": "infra/tfplan", "out/tfplan": "infra/out/tfplan",
		"../infra/tfplan": "../infra/tfplan", "out/../tfplan": "out/../tfplan", "/tfplan": "/tfplan", "": "",
	} {
		if got := r.codePath(path); got != want {
			t.Errorf("codePath(%q) = %q, want %q", path, got, want)
		}
	}
}

// TestPlanPaths proves that the checkout gets each valid path of an output one time, and
// only in a plan phase: an apply phase writes no plan that the server stores.
func TestPlanPaths(t *testing.T) {
	t.Parallel()

	var first, second protocol.Step

	first.Outputs = []protocol.Output{
		{Kind: "plan-apply", Path: "tfplan", Args: nil, StandardOutput: false, Needed: false},
		{Kind: "plan-display", Path: "../x", Args: nil, StandardOutput: false, Needed: false},
	}
	second.Outputs = []protocol.Output{
		{Kind: "plan-display", Path: "out/plan.json", Args: nil, StandardOutput: false, Needed: false},
		{Kind: "plan-apply", Path: "tfplan", Args: nil, StandardOutput: false, Needed: false},
	}

	for phase, want := range map[job.PhaseKind][]string{
		job.PhasePlan: {"tfplan", "out/plan.json"}, job.PhaseApply: nil,
	} {
		a := new(protocol.Assignment)
		a.Phase, a.Steps = string(phase), []protocol.Step{first, second}

		if got := planPaths(a); !slices.Equal(got, want) {
			t.Errorf("planPaths(%s) = %q, want %q", phase, got, want)
		}
	}
}

// TestLate proves that the error of a late source names the time of each part.
func TestLate(t *testing.T) {
	t.Parallel()

	start := time.Unix(0, 0)
	for _, tc := range []struct {
		checkout, now time.Time
		want          string
	}{
		{time.Time{}, start.Add(10 * time.Minute), "the download used 10m0s and the checkout used 0s of 10m0s"},
		{
			start.Add(9 * time.Minute), start.Add(10 * time.Minute),
			"the download used 9m0s and the checkout used 1m0s of 10m0s",
		},
	} {
		times := sourceTimes{download: start, checkout: tc.checkout}

		err := times.late(tc.now, 10*time.Minute, errWork)
		if !errors.Is(err, errSourceTime) || !errors.Is(err, errWork) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("late = %v, want %q", err, tc.want)
		}
	}
}

// TestCheckoutLimit proves that the step child has the time that the launcher has.
func TestCheckoutLimit(t *testing.T) {
	t.Parallel()

	if stepchild.MaxCheckout != runner.SourceWait {
		t.Errorf("the child has %s for a checkout, and the launcher has %s", stepchild.MaxCheckout, runner.SourceWait)
	}
}

// TestEnterCodeRefusesALink proves that the directory of a code location cannot lead out
// of the checkout, as if the checkout had let such a link pass.
func TestEnterCodeRefusesALink(t *testing.T) {
	t.Parallel()

	r := sourcePhase(t)
	outside := t.TempDir()

	for name, target := range map[string]string{
		"absolute": outside, "above": "..", "loop": "loop", "none": "missing",
	} {
		if err := os.Symlink(target, filepath.Join(r.checkout, name)); err != nil {
			t.Fatal(err)
		}

		if err := r.enterCode(name); !errors.Is(err, stepchild.ErrNoCode) {
			t.Errorf("the link %q to %q = %v, want ErrNoCode", name, target, err)
		}
	}
}

// TestRemoveCheckout proves that only files that the checkout wrote go away.
func TestRemoveCheckout(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		cause error
		stays bool
	}{
		{"a failure", errWork, false},
		{"a stuck child", errCheckoutStuck, true},
		{"other files", checkout.ErrNotEmpty, true},
	} {
		r := sourcePhase(t)
		r.removeCheckout(t.Context(), tc.cause)

		if _, err := os.Stat(r.checkout); (err == nil) != tc.stays {
			t.Errorf("%s: the checkout: %v, want it to stay: %v", tc.name, err, tc.stays)
		}
	}
}
