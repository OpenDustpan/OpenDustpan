//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package run_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// writeCheckoutFile writes a file in the checkout of cfg before Run starts.
func writeCheckoutFile(t *testing.T, cfg runConfig, rel, content string) {
	t.Helper()

	path := filepath.Join(cfg.workDir, "checkout", rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("make the directory: %v", err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// wantKept checks that the finish reports a kept recovery file of step with body.
func wantKept(t *testing.T, f *fakeServer, body string) {
	t.Helper()

	report := f.finish.UnstoredState
	if report == nil || report.Step != "apply" || report.Result != job.UnstoredKept || report.Reason != "" ||
		report.Size == nil || *report.Size != int64(len(body)) || report.SHA256 != sum(body) {
		t.Fatalf("finish = %+v, report = %+v; want kept file of %q with %d bytes and sha %s",
			f.finish, report, "apply", len(body), sum(body))
	}

	if f.unstored["apply"] != body {
		t.Fatalf("uploaded file of %q = %q, want %q", "apply", f.unstored["apply"], body)
	}
}

// TestRecoveryFileUploadsAfterChangingStep checks that the launcher uploads a
// new errored.tfstate after the processes of a changing step ended and before
// the step end, that the finish names the kept file, and that no log holds the
// content or the path of the step.
func TestRecoveryFileUploadsAfterChangingStep(t *testing.T) {
	t.Parallel()

	const body = "secret-state-bytes"
	step := changing(step("apply", "sh", "-c", "printf %s '"+body+"' > errored.tfstate"))
	step.Dir = "net"

	f := newFake(step)
	cfg := config(t, f)
	writeCheckoutFile(t, cfg, "net/source.txt", "code")

	wantExit(t, cfg, launcher.ExitOK)

	if f.finish == nil || f.finish.Succeeded {
		t.Fatalf("finish = %+v, want a failed phase after a recovery file", f.finish)
	}

	wantKept(t, f, body)

	if !f.unstoredAtEnd["apply"] {
		t.Fatal("the launcher ended the step before it uploaded the recovery file")
	}

	for _, text := range []string{
		f.stepLog("apply"), f.log("apply"), cfg.messages.String(),
	} {
		if strings.Contains(text, body) || strings.Contains(text, "errored.tfstate") ||
			strings.Contains(text, "net/source.txt") {
			t.Fatalf("log = %q, want no content and no path", text)
		}
	}
}

// TestRecoveryFileAbsent checks that a missing file and a file with the same
// size and hash as before the step leave no report and do not fail the phase.
//
//nolint:gocognit // The table checks each baseline and output case.
func TestRecoveryFileAbsent(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		before  string
		script  string
		wantUp  bool
		wantNew string
	}{
		{"no file", "", "true", false, ""},
		{"same bytes", "source-state", "printf %s source-state > errored.tfstate", false, ""},
		{"other bytes", "source-state", "printf %s another-state > errored.tfstate", true, "another-state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			step := changing(step("apply", "sh", "-c", tc.script))
			f := newFake(step)
			cfg := config(t, f)

			if tc.before != "" {
				writeCheckoutFile(t, cfg, "errored.tfstate", tc.before)
			}

			wantExit(t, cfg, launcher.ExitOK)

			if !tc.wantUp {
				if f.finish == nil || !f.finish.Succeeded || f.finish.UnstoredState != nil {
					t.Fatalf("finish = %+v, want success with no recovery file", f.finish)
				}

				if _, ok := f.unstored["apply"]; ok {
					t.Fatalf("uploaded = %q, want no upload", f.unstored["apply"])
				}

				return
			}

			if f.finish == nil || f.finish.Succeeded {
				t.Fatalf("finish = %+v, want a failed phase after a recovery file", f.finish)
			}

			wantKept(t, f, tc.wantNew)
		})
	}
}

// TestRecoveryFileUploadsAfterEveryEnd checks that the launcher uploads the
// recovery file after an exit code, a timeout, a cancel and a lost claim.
func TestRecoveryFileUploadsAfterEveryEnd(t *testing.T) {
	t.Parallel()

	ends := map[string]func(t *testing.T, f *fakeServer, cfg *runConfig, step *protocol.Step, marker string){
		"exit code": func(_ *testing.T, _ *fakeServer, _ *runConfig, step *protocol.Step, _ string) {
			step.Args = []string{"sh", "-c", "printf %s 'state-exit' > errored.tfstate; exit 7"}
		},
		"timeout": func(_ *testing.T, _ *fakeServer, cfg *runConfig, step *protocol.Step, _ string) {
			step.Timeout = protocol.FromStd(300 * time.Millisecond)
			step.Args = []string{"sh", "-c", "printf %s 'state-timeout' > errored.tfstate; sleep 30"}
			cfg.Grace = func(bool) time.Duration { return 50 * time.Millisecond }
		},
		"cancel": func(_ *testing.T, f *fakeServer, cfg *runConfig, step *protocol.Step, marker string) {
			step.Args = []string{
				"sh", "-c", "printf %s 'state-cancel' > errored.tfstate; touch '" + marker + "'; sleep 30",
			}
			cfg.Grace = func(bool) time.Duration { return 50 * time.Millisecond }
			f.renew = func(int) *session.Response {
				if _, err := os.Stat(marker); err != nil {
					return nil
				}

				return answer(200, &protocol.RenewResponse{
					ExpiresAt: time.Now(), Lease: protocol.FromStd(time.Minute), Canceled: true, SessionOpen: false,
				})
			}
		},
		"lost claim": func(_ *testing.T, f *fakeServer, _ *runConfig, step *protocol.Step, marker string) {
			step.Args = []string{
				"sh", "-c", "printf %s 'state-lost' > errored.tfstate; touch '" + marker + "'; sleep 30",
			}
			f.renew = func(int) *session.Response {
				if _, err := os.Stat(marker); err != nil {
					return nil
				}

				return refusal(409, protocol.ErrorClaimLost)
			}
		},
	}

	bodies := map[string]string{
		"exit code": "state-exit", "timeout": "state-timeout", "cancel": "state-cancel", "lost claim": "state-lost",
	}
	wants := map[string]launcher.ExitCode{
		"exit code": launcher.ExitOK, "timeout": launcher.ExitOK, "cancel": launcher.ExitOK,
		"lost claim": launcher.ExitClaimLost,
	}

	for name, install := range ends {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			step := changing(step("apply", "true"))
			f := newFake(step)
			cfg := config(t, f)
			marker := filepath.Join(t.TempDir(), "ready")
			install(t, f, &cfg, &f.assignment.Steps[0], marker)

			wantExit(t, cfg, wants[name])

			if f.finish == nil || f.finish.Succeeded {
				t.Fatalf("finish = %+v, want a failed phase after %s", f.finish, name)
			}

			wantKept(t, f, bodies[name])

			if name == "lost claim" && !f.finish.LeaseLost {
				t.Fatalf("finish = %+v, want a late result after the lost claim", f.finish)
			}
		})
	}
}

// TestRecoveryFileLostReasons is the table of a recovery file that the launcher
// finds but does not store: a file over the limit, a link, a pipe, a directory,
// a server refusal, no answer and a file that changes between hash and upload.
//
//nolint:cyclop,gocognit // The table covers each lost reason and upload end.
func TestRecoveryFileLostReasons(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		script   string
		answer   func(f *fakeServer, file string) func(int, *session.StreamRequest) (*session.Response, error)
		reason   string
		wantSize bool
		wantHash bool
	}{
		{
			name: "too large", script: "truncate -s 33554433 errored.tfstate",
			reason: job.UnstoredTooLarge, wantSize: true,
		},
		{
			name: "a link", script: "ln -s /etc/passwd errored.tfstate",
			reason: job.UnstoredNotReadable,
		},
		{
			name: "a pipe", script: "mkfifo errored.tfstate",
			reason: job.UnstoredNotReadable,
		},
		{
			name: "a directory", script: "mkdir errored.tfstate",
			reason: job.UnstoredNotReadable,
		},
		{
			name: "server refusal", script: "printf %s 'state-refused' > errored.tfstate",
			answer: func(*fakeServer, string) func(int, *session.StreamRequest) (*session.Response, error) {
				return func(int, *session.StreamRequest) (*session.Response, error) {
					return refusal(401, protocol.ErrorBadProof), nil
				}
			},
			reason: job.UnstoredNotAccepted, wantSize: true, wantHash: true,
		},
		{
			name: "no answer", script: "printf %s 'state-away' > errored.tfstate",
			answer: func(*fakeServer, string) func(int, *session.StreamRequest) (*session.Response, error) {
				return func(int, *session.StreamRequest) (*session.Response, error) {
					return nil, errors.ErrUnsupported
				}
			},
			reason: job.UnstoredNotAccepted, wantSize: true, wantHash: true,
		},
		{
			name: "the file changes between reads", script: "printf %s 'state-first' > errored.tfstate",
			answer: func(f *fakeServer, file string) func(int, *session.StreamRequest) (*session.Response, error) {
				return func(_ int, req *session.StreamRequest) (*session.Response, error) {
					if err := os.WriteFile(file, []byte("state-other"), 0o600); err != nil {
						return nil, fmt.Errorf("replace the recovery file: %w", err)
					}

					return f.servePart(req)
				}
			},
			reason: job.UnstoredNotAccepted, wantSize: true, wantHash: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			step := changing(step("apply", "sh", "-c", tc.script))
			f := newFake(step)
			cfg := config(t, f)
			file := filepath.Join(cfg.workDir, "checkout", "errored.tfstate")

			if tc.answer != nil {
				f.streamAnswer = tc.answer(f, file)
			}

			wantExit(t, cfg, launcher.ExitOK)

			if f.finish == nil || f.finish.Succeeded {
				t.Fatalf("finish = %+v, want a failed phase after a lost file", f.finish)
			}

			report := f.finish.UnstoredState
			if report == nil || report.Step != "apply" || report.Result != job.UnstoredLost ||
				report.Reason != tc.reason {
				t.Fatalf("report = %+v, want lost file with reason %q", report, tc.reason)
			}

			if tc.wantSize != (report.Size != nil) {
				t.Fatalf("report size = %v, want present = %t", report.Size, tc.wantSize)
			}

			if tc.wantHash != (report.SHA256 != "") {
				t.Fatalf("report sha = %q, want present = %t", report.SHA256, tc.wantHash)
			}

			if tc.wantHash {
				body := strings.TrimPrefix(tc.script, "printf %s '")
				body, _, _ = strings.Cut(body, "'")
				if report.SHA256 != sum(body) {
					t.Fatalf("report sha = %q, want %s", report.SHA256, sum(body))
				}
			}
		})
	}
}

// TestARecoveryFileEndsThePhase checks that no later changing step starts
// after one left a recovery file, also with allowFailure, and that the finish
// names the step's report.
func TestARecoveryFileEndsThePhase(t *testing.T) {
	t.Parallel()

	for _, exitZero := range []bool{false, true} {
		name := "allowed failure"
		script := "printf %s state > errored.tfstate; exit 7"
		if exitZero {
			name = "exit zero"
			script = "printf %s state > errored.tfstate"
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			marker := filepath.Join(t.TempDir(), "second")
			first := changing(step("apply", "sh", "-c", script))
			first.AllowFailure = true
			second := changing(step("again", "touch", marker))

			f := newFake(first, second)
			wantExit(t, config(t, f), launcher.ExitOK)

			if f.finish == nil || f.finish.Succeeded || !strings.Contains(f.finish.Message, "step apply") {
				t.Fatalf("finish = %+v, want a failed phase that names step apply", f.finish)
			}

			wantKept(t, f, "state")

			if len(f.begun) != 1 || f.begun[0] != "apply" {
				t.Fatalf("begun = %v, want only apply", f.begun)
			}

			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the later changing step started: %v", err)
			}
		})
	}
}
