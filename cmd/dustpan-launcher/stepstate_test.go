package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
)

// TestRunModeMissingWorkDirStopsLauncher proves that a work directory that
// does not exist stops the launcher with the sandbox exit code, names the
// directory and --work-dir, and calls no session.
func TestRunModeMissingWorkDirStopsLauncher(t *testing.T) {
	var messages bytes.Buffer

	called := false
	old := runLauncher

	runLauncher = func(context.Context, *run.Config) launcher.ExitCode {
		called = true

		return launcher.ExitOK
	}
	t.Cleanup(func() { runLauncher = old })

	missing := filepath.Join(t.TempDir(), "missing")
	code := runMode(&argsOf(missing), slog.New(slog.NewTextHandler(&messages, nil)))

	if code != launcher.ExitSandbox {
		t.Fatalf("runMode = %d, want ExitSandbox; messages: %s", code, messages.String())
	}

	if called {
		t.Fatal("runMode opened a session for a missing work directory")
	}

	text := messages.String()
	if !strings.Contains(text, missing) || !strings.Contains(text, "--work-dir") {
		t.Fatalf("messages = %q, want the directory %q and --work-dir", text, missing)
	}

	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("the launcher made the work directory %q", missing)
	}
}

// TestRunModeOpenWorkDirFails proves that a relative work directory and the
// root stop the launcher before any step.
func TestRunModeOpenWorkDirFails(t *testing.T) {
	tests := []struct {
		name    string
		workDir string
	}{
		{"relative", "relative-work"},
		{"root", "/"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var messages bytes.Buffer

			called := false
			old := runLauncher

			runLauncher = func(context.Context, *run.Config) launcher.ExitCode {
				called = true

				return launcher.ExitOK
			}
			t.Cleanup(func() { runLauncher = old })

			code := runMode(&argsOf(tt.workDir), slog.New(slog.NewTextHandler(&messages, nil)))
			if code != launcher.ExitSandbox {
				t.Fatalf("runMode = %d, want ExitSandbox; messages: %s", code, messages.String())
			}

			if called {
				t.Fatal("runMode opened a session for a refused work directory")
			}

			text := messages.String()
			if !strings.Contains(text, tt.workDir) || !strings.Contains(text, "--work-dir") {
				t.Fatalf("messages = %q, want the value %q and --work-dir", text, tt.workDir)
			}
		})
	}
}

// TestRunModeStepsMkdirFails proves that a work directory that cannot hold
// the steps directory stops the launcher before any step.
func TestRunModeStepsMkdirFails(t *testing.T) {
	workDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(workDir, "steps"), []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write the file steps: %v", err)
	}

	var messages bytes.Buffer

	called := false
	old := runLauncher

	runLauncher = func(context.Context, *run.Config) launcher.ExitCode {
		called = true

		return launcher.ExitOK
	}
	t.Cleanup(func() { runLauncher = old })

	code := runMode(&argsOf(workDir), slog.New(slog.NewTextHandler(&messages, nil)))
	if code != launcher.ExitSandbox {
		t.Fatalf("runMode = %d, want ExitSandbox; messages: %s", code, messages.String())
	}

	if called {
		t.Fatal("runMode opened a session when the steps directory failed")
	}

	if !strings.Contains(messages.String(), "--work-dir") {
		t.Fatalf("messages = %q, want --work-dir", messages.String())
	}
}

// TestNewStepStateFailsClosed proves that the store fails closed on a work
// directory that does not exist or cannot hold the steps directory.
func TestNewStepStateFailsClosed(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(t *testing.T, workDir string)
		wantErr bool
	}{
		{
			"a missing work directory",
			func(t *testing.T, workDir string) {
				t.Helper()

				if err := os.Remove(workDir); err != nil {
					t.Fatalf("remove the work directory: %v", err)
				}
			},
			true,
		},
		{
			"a file named steps",
			func(t *testing.T, workDir string) {
				t.Helper()

				if err := os.WriteFile(filepath.Join(workDir, "steps"), []byte("x"), 0o600); err != nil {
					t.Fatalf("write the file steps: %v", err)
				}
			},
			true,
		},
		{
			"an existing steps directory",
			func(t *testing.T, workDir string) {
				t.Helper()

				if err := os.Mkdir(filepath.Join(workDir, "steps"), 0o700); err != nil {
					t.Fatalf("make the steps directory: %v", err)
				}
			},
			false,
		},
		{"a good work directory", func(*testing.T, string) {}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workDir := t.TempDir()
			tt.setup(t, workDir)

			state, err := newStepState(workDir)
			if tt.wantErr {
				if err == nil {
					t.Fatal("newStepState = nil error, want a failure")
				}

				return
			}

			if err != nil {
				t.Fatalf("newStepState = %v", err)
			}

			if state == nil {
				t.Fatal("newStepState = nil store")
			}

			if closeErr := state.Close(); closeErr != nil {
				t.Fatalf("close the store: %v", closeErr)
			}
		})
	}
}

// TestLogAuditWritesTheRefusal proves that a refusal reaches the launcher
// log with the claim, the step and the reason.
func TestLogAuditWritesTheRefusal(t *testing.T) {
	var messages bytes.Buffer

	log := slog.New(slog.NewTextHandler(&messages, nil))

	if err := (logAudit{log: log}).RecordStepRefusal(t.Context(), "job-1/plan", "step", "a bad program"); err != nil {
		t.Fatalf("RecordStepRefusal = %v", err)
	}

	text := messages.String()
	for _, want := range []string{"job-1/plan", "step", "a bad program"} {
		if !strings.Contains(text, want) {
			t.Fatalf("messages = %q, want %q", text, want)
		}
	}
}

// argsOf returns the launcher arguments of a run with workDir.
func argsOf(workDir string) *launcher.Args {
	return &launcher.Args{
		Mode: launcher.ModeRun, Server: "https://dustpan.example.com", Handoff: "", Coordinator: "", CAFile: "",
		TokenFile: "", WorkDir: workDir, SecretsDir: "", Dest: "", HelperArgs: nil,
	}
}
