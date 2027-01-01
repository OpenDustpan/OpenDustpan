package run_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errMarker is the error of a marker that cannot read the plan.
var errMarker = errors.New("not a plan")

// markCall is one call of a plan marker in a test.
type markCall struct {
	tool, plan string
	texts      []string
}

// markedPhase returns a plan phase with one tool step that got the secrets of creds,
// and whose readable plan is out.
func markedPhase(t *testing.T, creds protocol.CredentialsResponse, out protocol.Output) (*fakeServer, runConfig) {
	t.Helper()

	tool := planStep("plan", "printf %s 'pw="+profileSecret+"' > show.json", out)
	tool.Role = string(job.RoleTool)

	f := newFake(tool, step("after", "true"))
	f.assignment.Profiles = jobProfiles()
	f.credentials = func(string) *session.Response { return answer(200, &creds) }

	return f, config(t, f)
}

// recordingMarker returns a marker that adds each call to calls and answers result.
func recordingMarker(calls *[]markCall, result string) run.PlanMarker {
	return func(_ context.Context, tool string, display io.Reader, texts [][]byte) ([]byte, error) {
		plan, err := io.ReadAll(display)
		if err != nil {
			return nil, fmt.Errorf("read the plan: %w", err)
		}

		call := markCall{tool: tool, plan: string(plan), texts: nil}
		for _, text := range texts {
			call.texts = append(call.texts, string(text))
		}

		*calls = append(*calls, call)

		return []byte(result), nil
	}
}

// TestTheReadablePlanHidesTheProfile proves that the server gets the plan of the marker
// and its hash, and that the marker gets each text that the log hides.
func TestTheReadablePlanHidesTheProfile(t *testing.T) {
	t.Parallel()

	creds := profileCredentials()
	creds.Secrets = append(creds.Secrets, []byte("another form"))

	f, cfg := markedPhase(t, creds, programOutput("cat show.json"))

	var calls []markCall

	cfg.MarkPlan = recordingMarker(&calls, "pw is hidden")

	wantExit(t, cfg, launcher.ExitOK)

	if len(calls) != 1 || calls[0].tool != "opentofu" || calls[0].plan != "pw="+profileSecret ||
		!slices.Equal(calls[0].texts, []string{profileSecret, "another form"}) {
		t.Fatalf("calls of the marker = %+v, want one with the plan and each secret", calls)
	}

	if f.planParts[displayKind] != "pw is hidden" || len(f.commits) != 1 ||
		f.commits[0].Parts[0].SHA256 != sum("pw is hidden") || f.finish == nil || !f.finish.Succeeded {
		t.Fatalf("parts = %q, commits = %+v, want the plan of the marker", f.planParts, f.commits)
	}

	left, err := filepath.Glob(filepath.Join(cfg.WorkDir, "output-*"))
	if err != nil || len(left) != 0 {
		t.Fatalf("files = %v, %v, want no file of the output", left, err)
	}

	wantNoOpenFile(t, cfg.WorkDir)
}

// TestAPlanWithNoSecretNeedsNoMarks proves that a profile with no secret changes nothing,
// also for a readable plan from a file.
func TestAPlanWithNoSecretNeedsNoMarks(t *testing.T) {
	t.Parallel()

	creds := profileCredentials()
	creds.Secrets = nil

	for name, out := range map[string]protocol.Output{
		"a program": programOutput("cat show.json"), "a file": output(displayKind, "show.json"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, cfg := markedPhase(t, creds, out)
			wantExit(t, cfg, launcher.ExitOK)

			if f.planParts[displayKind] != "pw="+profileSecret || len(f.commits) != 1 {
				t.Fatalf("parts = %q, want the output as it is", f.planParts)
			}
		})
	}
}

// TestAPlanWithNoMarksIsNotStored is the table of the readable plans that the launcher
// cannot mark. The phase fails with the reason, the server gets no part of the plan, and
// no text shows the secret.
func TestAPlanWithNoMarksIsNotStored(t *testing.T) {
	t.Parallel()

	fails := func(err error) run.PlanMarker {
		return func(context.Context, string, io.Reader, [][]byte) ([]byte, error) { return nil, err }
	}

	program := programOutput("cat show.json")

	for name, tc := range map[string]struct {
		out  protocol.Output
		mark run.PlanMarker
		want string
	}{
		"no marker": {
			out: program, mark: nil,
			want: `cannot hide the secrets of the profile in output "plan-display" of this tool; remove the output`,
		},
		"another tool": {
			out: program, mark: fails(fmt.Errorf("%w: x", run.ErrPlanTool)), want: `output "plan-display" of this tool`,
		},
		"a file": {
			out: output(displayKind, "show.json"), mark: fails(nil),
			want: `output "plan-display" is a file, so the launcher cannot hide the secrets in it; remove the output`,
		},
		"a plan that the marker cannot read": {
			out: program, mark: fails(fmt.Errorf("%w at %s", errMarker, profileSecret)), want: `is not a plan of "tofu show -json"`,
		},
		"an empty result": {out: program, mark: fails(nil), want: `is not a plan of "tofu show -json"`},
		"a limit of the marker": {
			out: program, mark: fails(fmt.Errorf("%w: x", run.ErrPlanLimit)),
			want: "more than 64 MiB with their marks, or an address that is too long; put fewer resources in one workspace",
		},
		"a plan above the limit": {
			out: programOutput(fmt.Sprintf("head -c %d /dev/zero", run.MaxMarkedPlan+1)),
			mark: func(context.Context, string, io.Reader, [][]byte) ([]byte, error) {
				return []byte("the marker ran"), nil
			},
			want: "more than 64 MiB with their marks",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, cfg := markedPhase(t, profileCredentials(), tc.out)
			cfg.MarkPlan = tc.mark

			wantExit(t, cfg, launcher.ExitOK)
			wantFailed(t, f, tc.want)
			wantNoPlan(t, f, tc.want)

			if !strings.HasPrefix(f.finish.Message, "step plan: ") {
				t.Errorf("message = %q, want the name of the step", f.finish.Message)
			}

			if f.streams != 0 || strings.Contains(f.finish.Message+f.log("plan")+cfg.messages.String(), profileSecret) {
				t.Errorf("streams = %d, want no upload and no secret in a text", f.streams)
			}

			if left, err := os.ReadDir(cfg.WorkDir); err != nil || slices.ContainsFunc(left, func(e os.DirEntry) bool {
				return strings.HasPrefix(e.Name(), "output-")
			}) {
				t.Errorf("files = %v, %v, want no file of the output", left, err)
			}
		})
	}
}
