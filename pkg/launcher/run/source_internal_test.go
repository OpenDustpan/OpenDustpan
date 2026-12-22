package run

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"opendustpan.org/opendustpan/pkg/launcher/checkout"
	"opendustpan.org/opendustpan/pkg/launcher/session"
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
	r.checkout = filepath.Join(r.cfg.WorkDir, "checkout")

	if err := os.Mkdir(r.checkout, 0o700); err != nil {
		t.Fatal(err)
	}

	return r
}

// TestWorkDir proves that a step runs in the directory of the code location, and that
// neither that directory nor the one of the step leads out of its parent.
func TestWorkDir(t *testing.T) {
	t.Parallel()

	r := sourcePhase(t)
	r.sess = new(session.Session)

	for _, dir := range []string{"infra/net/sub", "other"} {
		if err := os.MkdirAll(filepath.Join(r.checkout, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	for _, tt := range []struct {
		source *protocol.Source
		dir    string
		want   string
	}{
		{nil, "", "."},
		{nil, "other", "other"},
		{codeIn(""), "other", "other"},
		{codeIn("infra/net"), "", "infra/net"},
		{codeIn("infra/net"), "sub", "infra/net/sub"},
		{codeIn("infra/net"), "../../other", ""},
		{codeIn("infra/net"), "/", ""},
		{codeIn("../checkout/infra"), "", ""},
		{codeIn("infra/net"), "gone", ""},
	} {
		r.sess.Assignment.Source = tt.source

		got, err := r.workDir(tt.dir)
		if tt.want == "" {
			if !errors.Is(err, ErrStepRefused) {
				t.Errorf("workDir(%q) of %+v = %q, %v; want ErrStepRefused", tt.dir, tt.source, got, err)
			}

			continue
		}

		if want := filepath.Join(r.checkout, tt.want); err != nil || got != want {
			t.Errorf("workDir(%q) of %+v = %q, %v; want %q", tt.dir, tt.source, got, err, want)
		}
	}
}

// codeIn returns a source whose code location has the directory dir.
func codeIn(dir string) *protocol.Source {
	return &protocol.Source{
		Commit: "", ObjectFormat: "", PackSHA256: "", PackSize: 0, Directory: dir, Submodules: nil, LargeFiles: nil,
	}
}

// TestStopEndsTheSource proves that a stop ends the context of the work with no other
// event, for example a renewal.
func TestStopEndsTheSource(t *testing.T) {
	t.Parallel()

	r := sourcePhase(t)

	synctest.Test(t, func(t *testing.T) {
		stop := make(chan struct{})
		r.cfg.Stop = stop

		work, end := r.untilStopped(t.Context())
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
