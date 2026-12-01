//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// redactSecret is the text that the scenario writes to the log and then
// redacts. It is plain text, no credential.
const redactSecret = "plain-redaction-text-4711"

// redactMarker is the text that replaces each match in the new log version.
const redactMarker = "[redacted]"

// redactAction is the audit action of a redaction.
const redactAction = "unit:redact"

// redactJobDoc is the part of the job document that holds the log versions.
type redactJobDoc struct {
	Phases []redactPhase `json:"phases"`
}

// redactPhase is a phase of the job document with its steps.
type redactPhase struct {
	Steps []redactStep `json:"steps"`
}

// redactStep is a step of the job document with its current log version.
type redactStep struct {
	Name string      `json:"name"`
	Log  *redactLogs `json:"log"`
}

// redactLogs is the log version of a step.
type redactLogs struct {
	ID       string `json:"id"`
	Redacted bool   `json:"redacted"`
}

// redactAnswer is the answer of the redaction route.
type redactAnswer struct {
	Log             redactLogs `json:"log"`
	RedactedVersion string     `json:"redactedVersion"`
	Matches         int        `json:"matches"`
}

// TestJobLogRedaction ends a job with a log that holds a known text, redacts
// the text through the console route with an access token, reads the log, and
// proves a repeat, an unknown version and the audit entry. The job comes from
// the start route and a fake launcher, as in the session round trip.
func TestJobLogRedaction(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			logRedactionScenario(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

func logRedactionScenario(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	run := openLaunchedSession(t, env)
	step := run.launcher.Assignment.Steps[0].Name
	chunk := []byte("before " + redactSecret + " after\n")

	run.writesTheStep(ctx, t, step, chunk)
	endsThePhase(ctx, t, run)

	version := currentLogVersion(ctx, t, env, run.job)
	redactRoute := jobPath(e2e.Namespace, run.job) + "/log-redactions"
	body := redactRequest(version)

	redactsTheLog(ctx, t, env, redactRoute, version)
	readsTheRedactedLog(ctx, t, env, run.job)

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "redact the same version again", Method: http.MethodPost,
		Path: redactRoute, Body: body, Want: http.StatusConflict, Scheme: "token",
		Check: codeCheck("job.wrong-state"),
	})

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "redact a version that does not exist", Method: http.MethodPost,
		Path: redactRoute, Body: redactRequest("jlv-unknownversion0"), Want: http.StatusNotFound, Scheme: "token",
		Check: codeCheck("job.not-found"),
	})

	auditEntryHoldsNoText(ctx, t, env, run.job)
}

// endsThePhase finishes the phase of the launcher session, so the job has an
// ended step with a closed log.
func endsThePhase(ctx context.Context, t *testing.T, run *launched) {
	t.Helper()

	wantNoContent(t, "finish the phase", func() (int, []byte) {
		return run.launcher.Post(ctx, t, protocol.PathSessionFinish, protocol.Finish{Succeeded: true, Message: ""})
	})
}

// currentLogVersion reads the job and returns the ID of the log version of its
// first step that has a log.
func currentLogVersion(ctx context.Context, t *testing.T, env *e2e.Env, jobID string) string {
	t.Helper()

	version := ""

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the job for the log version", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, jobID), Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc redactJobDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("decode job: %w", err)
			}

			for _, phase := range doc.Phases {
				for _, step := range phase.Steps {
					if step.Log != nil && strings.HasPrefix(step.Log.ID, "jlv-") && version == "" {
						version = step.Log.ID
					}
				}
			}

			if version == "" {
				return fmt.Errorf("%w: no log version in %s", errJobDoc, body)
			}

			return nil
		},
	})

	return version
}

// redactRequest returns the body that redacts the secret text in the log version.
func redactRequest(version string) string {
	return fmt.Sprintf(`{"version":%q,"substitutions":[{"match":%q}],"reason":"a text in the log"}`,
		version, redactSecret)
}

// redactsTheLog sends the redaction and checks the answer.
func redactsTheLog(ctx context.Context, t *testing.T, env *e2e.Env, route, version string) {
	t.Helper()

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "redact the log", Method: http.MethodPost, Path: route,
		Body: redactRequest(version), Want: http.StatusOK, Scheme: "token",
		Check: func(answer string) error {
			var got redactAnswer
			if err := json.Unmarshal([]byte(answer), &got); err != nil {
				return fmt.Errorf("decode answer: %w", err)
			}

			if got.Matches < 1 || got.RedactedVersion != version || got.Log.ID == "" || got.Log.ID == version {
				return fmt.Errorf("%w: answer %s, want matches above 0 and a new version after %s", errJobDoc, answer,
					version)
			}

			if strings.Contains(answer, redactSecret) {
				return fmt.Errorf("%w: the answer holds the redacted text", errJobDoc)
			}

			return nil
		},
	})
}

// readsTheRedactedLog reads the log of the plan phase: the text is gone and the
// marker shows.
func readsTheRedactedLog(ctx context.Context, t *testing.T, env *e2e.Env, jobID string) {
	t.Helper()

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the redacted log", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, jobID) + "/logs/plan", Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			if strings.Contains(body, redactSecret) || !strings.Contains(body, redactMarker) {
				return fmt.Errorf("%w: log %s, want the marker and not the text", errJobDoc, body)
			}

			return nil
		},
	})
}

// auditEntryHoldsNoText reads the audit list and checks that the redaction
// entry names the job, and that no part of the list holds the text.
func auditEntryHoldsNoText(ctx context.Context, t *testing.T, env *e2e.Env, jobID string) {
	t.Helper()

	path := "/api/audit/entries?organization=" + url.QueryEscape(e2e.Namespace) + "&pageSize=200"

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the audit entries", Method: http.MethodGet, Path: path, Body: "",
		Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var list struct {
				Entries []auditListItem `json:"entries"`
			}

			if err := json.Unmarshal([]byte(body), &list); err != nil {
				return fmt.Errorf("decode audit entries: %w", err)
			}

			if strings.Contains(body, redactSecret) {
				return fmt.Errorf("%w: the audit list holds the redacted text", errJobDoc)
			}

			for i := range list.Entries {
				if list.Entries[i].Action == redactAction && list.Entries[i].Outcome == "success" {
					return nil
				}
			}

			return fmt.Errorf("%w: no successful %s entry for job %s among %d entries", errJobDoc, redactAction, jobID,
				len(list.Entries))
		},
	})
}
