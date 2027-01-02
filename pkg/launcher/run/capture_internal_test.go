package run

import (
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const previewStart = `{"steps":[{"op":"create","urn":"urn:pulumi:dev::web::type::name","newState":{"property":"PRIVATE"}}],"diagnostics":[`

func captureRun(t *testing.T) (*phaseRun, *protocol.Step) {
	t.Helper()
	s := stepOf()
	s.Name, s.Role = "preview", "tool"
	s.Args = []string{
		"pulumi",
		"preview",
		"--non-interactive",
		"--stack=acme/web/dev",
		"--json",
		"--show-sames",
		"--show-replacement-steps",
	}
	s.Outputs = []protocol.Output{{Kind: "plan-display", StandardOutput: true, Args: nil, Path: "", Needed: false}}
	a := assignmentOf("job-1", "plan")
	a.Tool, a.Unit, a.Steps = "pulumi", "pulumi:acme/web/dev", []protocol.Step{s}
	r := guardRun(t, newGuardTransport(), a)
	if err := r.store.Store(s.Name, newStartingState(s.Name, guardClock())); err != nil {
		t.Fatal(err)
	}
	return r, &r.sess.Assignment.Steps[0]
}

// Exercise the process boundary directly. The earlier start check still refuses display.
func TestCaptureEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, doc, want string }{
		{"success", previewStart + `{"severity":"info","message":"hello HIDDEN"}]}`, "hello [masked]"},
		{"error", previewStart + `{"severity":"error","message":"error: HIDDEN"}]}`, "error: [masked]"},
		{"text", "PRIVATE", "not a readable"},
		{"truncated", previewStart + `{"severity":"info","message":"PRIVATE"}]`, "not a readable"},
		{"other", `{"diagnostics":[{"severity":"info","message":"PRIVATE"}]}`, "not a readable"},
		{"empty", "", "wrote no output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, s := captureRun(t)
			fake := stepOf()
			fake.Args = []string{"printf", "%s", tc.doc}
			cmd, err := r.command(&fake)
			if err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			log := launcher.NewMasker(func(p []byte) error { out.Write(p); return nil })
			if err = log.Add([]byte("HIDDEN")); err != nil {
				t.Fatal(err)
			}
			res, ran := r.execStarted(t.Context(), s, cmd, log, nil)
			if err = log.Close(); err != nil {
				t.Fatal(err)
			}
			if !ran || res.reason == "" || !strings.Contains(out.String(), tc.want) ||
				strings.Contains(out.String(), "PRIVATE") ||
				strings.Contains(out.String(), "HIDDEN") ||
				strings.Contains(out.String(), "diagnostics") {
				t.Fatalf("ran %v, result %+v, log %q", ran, res, out.String())
			}
		})
	}
}

func TestFailedCaptureIsMasked(t *testing.T) {
	t.Parallel()
	r, s := captureRun(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fake := stepOf()
	fake.Args = []string{exe, "failed-preview-child"}
	cmd, err := r.command(&fake)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	log := launcher.NewMasker(func(p []byte) error { out.Write(p); return nil })
	if err = log.Add([]byte("HIDDEN")); err != nil {
		t.Fatal(err)
	}
	res, ran := r.execStarted(t.Context(), s, cmd, log, nil)
	if err = log.Close(); err != nil {
		t.Fatal(err)
	}
	if !ran || res.exitCode != 7 || !strings.Contains(res.reason, "error diagnostic") {
		t.Fatalf("ran %v, result %+v", ran, res)
	}
	checkFailedLog(t, out.String())
}

func checkFailedLog(t *testing.T, text string) {
	t.Helper()
	if !strings.Contains(text, "stderr [masked]") || !strings.Contains(text, "urn:pulumi:[masked]: error: [masked]") ||
		strings.Contains(text, "PRIVATE") ||
		strings.Contains(text, "HIDDEN") {
		t.Fatalf("failed preview log %q", text)
	}
}

func TestCaptureRechecksDisplay(t *testing.T) {
	t.Parallel()
	r, s := captureRun(t)
	s.AllowFailure = true
	fake := stepOf()
	cmd, err := r.command(&fake)
	if err != nil {
		t.Fatal(err)
	}
	log := launcher.NewMasker(func([]byte) error { t.Fatal("unexpected log"); return nil })
	res, ran := r.execStarted(t.Context(), s, cmd, log, nil)
	if ran || res.reason != protocol.ErrDisplay.Error() {
		t.Fatalf("ran %v, result %+v", ran, res)
	}
}

func TestCaptureRefusesAnOpenOutput(t *testing.T) {
	t.Parallel()
	r, _ := captureRun(t)
	k, err := newKeptOutput(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(k.file)
	doc := previewStart + `{"severity":"info","message":"PRIVATE"}]}`
	if err = k.readFrom(io.MultiReader(strings.NewReader(doc), closedReader{})); err == nil {
		t.Fatal("accepted a read error")
	}
	log := launcher.NewMasker(func([]byte) error { t.Fatal("unexpected log"); return nil })
	if reason := r.previewReason(k, log); !strings.Contains(reason, "did not read the complete") {
		t.Fatal(reason)
	}
}

func TestCaptureLostClaim(t *testing.T) {
	t.Parallel()
	r, _ := captureRun(t)
	k, err := newKeptOutput(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(k.file)
	if err = k.readFrom(strings.NewReader(previewStart + `{"severity":"info","message":"PRIVATE"}]}`)); err != nil {
		t.Fatal(err)
	}
	log := launcher.NewMasker(func([]byte) error { t.Fatal("sent a log after a lost claim"); return nil })
	r.markLost()
	reason := r.previewReason(k, log)
	if err = log.Close(); err != nil || reason != claimLostReason {
		t.Fatalf("reason %q, close %v", reason, err)
	}
}

// TestCaptureChecksAfterFirstNote ends the phase while the first log write
// has control, after the check at entry to execStarted.
func TestCaptureChecksAfterFirstNote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(*phaseRun)
		want string
	}{
		{"lost", (*phaseRun).markLost, claimLostReason},
		{"expired", func(r *phaseRun) { r.phaseEnd = time.Unix(1, 0) }, phaseLimitReason(0)},
		{"cancel", func(r *phaseRun) { r.set(func() { r.canceled = true }) }, canceledReason},
		{"stop", func(r *phaseRun) { stop := make(chan struct{}); close(stop); r.cfg.Stop = stop }, stopReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, s := captureRun(t)
			r.start = func(*exec.Cmd) error { t.Error("start called after the phase ended"); return errFull }
			noted := false
			log := launcher.NewMasker(func([]byte) error {
				if !noted {
					noted = true
					tc.end(r)
				}
				return nil
			})
			cmd := exec.CommandContext(t.Context(), "true")
			res, ran := r.execStarted(t.Context(), s, cmd, log, nil)
			if !noted || ran || cmd.Process != nil || res.reason != tc.want {
				t.Fatalf("note %v, ran %v, result %+v, want %q", noted, ran, res, tc.want)
			}
		})
	}
}
