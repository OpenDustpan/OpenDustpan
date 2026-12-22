package runnerapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// profileText is a value of the profile in these tests. No answer to a refusal, no log
// and no audit entry holds it.
const profileText = "value-of-the-profile"

// errProfileStore stands for a failure of the store. Its text stays in the log.
var errProfileStore = errors.New("database gone")

// profileJobs is a job reader that adds one profile to the job, and changes the
// role and the arguments of its steps when role and args are set.
type profileJobs struct {
	inner runnerapi.JobReader
	role  job.StepRole
	args  []string
}

func (f profileJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	j, err := f.inner.Get(ctx, id)
	if err != nil {
		return job.Job{}, err
	}

	pin, err := job.NewProfilePin(job.ProfilePinParams{
		Attachment: "pat-1", Authority: "prn-1", Object: identity.NamespaceObject(j.Spec.Unit.Namespace()),
		Root: job.ProfileRevision{ID: "prf-1", Name: "app", Revision: 3}, Reads: nil,
	})
	if err != nil {
		return job.Job{}, err
	}

	j.Spec.Profiles = []job.ProfilePin{pin}

	for i := range j.Spec.Steps {
		if f.role != "" {
			j.Spec.Steps[i].Role = f.role
		}

		if f.args != nil {
			j.Spec.Steps[i].Args = f.args
		}
	}

	return j, nil
}

// fakeProfiles is an opener that answers values and err, and runs during at
// each open.
type fakeProfiles struct {
	values profile.JobValues
	err    error
	during func()
	calls  []string
}

func (f *fakeProfiles) OpenJobProfiles(
	_ context.Context, by audit.Entry, j *job.Job, phase job.PhaseKind, step string,
) (profile.JobValues, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s %s %s %s", by.Subject, j.ID, phase, step))

	if f.during != nil {
		f.during()
	}

	return f.values, f.err
}

// profileValues returns one value of each kind.
func profileValues() profile.JobValues {
	return profile.JobValues{
		Files:     []profile.JobFile{{Name: "kubeconfig", Content: []byte(profileText), Variable: "KUBECONFIG"}},
		Variables: map[string]string{"REGION": "eu", "ACCOUNT": "42"},
		Values:    json.RawMessage(`{"password":"` + profileText + `"}`),
		Secrets:   [][]byte{[]byte(profileText)},
	}
}

// newProfileEnv is a token environment whose job has a profile. A nil open means
// a server with no opener.
func newProfileEnv(t *testing.T, open *fakeProfiles, role job.StepRole) *tokenEnv {
	t.Helper()

	s := newTokenEnv(t, 0, 0, func(cfg *runnerapi.Config) {
		cfg.Jobs = profileJobs{inner: cfg.Jobs, role: role, args: nil}

		if open != nil {
			cfg.Profiles = open
		}
	})
	s.launch()

	return s
}

// checkNoValue checks that a refusal gave no token and shows no value.
func checkNoValue(t *testing.T, s *tokenEnv, body []byte) {
	t.Helper()

	if len(issuedEntries(t, s)) != 0 {
		t.Error("the refused step got a token")
	}

	if strings.Contains(string(body), profileText) || strings.Contains(s.logs.String(), profileText) {
		t.Error("the answer or the log holds a value of the profile")
	}

	for _, e := range refusedEntries(t, s) {
		if text := fmt.Sprintf("%+v", e); strings.Contains(text, profileText) {
			t.Error("the audit entry holds a value of the profile")
		}
	}
}

// TestSessionCredentialsProfile proves that a tool step gets each value of the
// profiles, and that the opener gets the session, the job, the phase and the step.
func TestSessionCredentialsProfile(t *testing.T) {
	t.Parallel()

	open := &fakeProfiles{values: profileValues(), err: nil, during: nil, calls: nil}
	s := newProfileEnv(t, open, "")

	status, body := s.ask("plan")
	if status != http.StatusOK {
		t.Fatalf("credentials = %d %s, want 200", status, body)
	}

	var got protocol.CredentialsResponse

	decode(t, body, &got)

	if fmt.Sprint(got.Profiles) != "[{app 3}]" {
		t.Errorf("profiles = %v, want the revision of the job", got.Profiles)
	}

	if len(got.Files) != 1 || got.Files[0].Name != "kubeconfig" || got.Files[0].PathVariable != "KUBECONFIG" ||
		string(got.Files[0].Content) != profileText {
		t.Errorf("files = %+v", got.Files)
	}

	if want := "[{ACCOUNT 42} {REGION eu}]"; fmt.Sprint(got.Variables) != want {
		t.Errorf("variables = %v, want %s", got.Variables, want)
	}

	if string(got.Values) != string(profileValues().Values) || len(got.Secrets) != 1 ||
		string(got.Secrets[0]) != profileText || got.Token == "" {
		t.Errorf("values, secrets or token are not those of the job")
	}

	want := fmt.Sprintf("%s %s plan plan", s.l.id, s.job.ID)
	if len(open.calls) != 1 || open.calls[0] != want {
		t.Errorf("opens = %q, want %q", open.calls, want)
	}

	if strings.Contains(s.logs.String(), profileText) {
		t.Error("the log holds a value of the profile")
	}
}

// TestSessionNamesTheProfiles proves that the assignment names the profiles of the
// job and marks the steps that take their values.
func TestSessionNamesTheProfiles(t *testing.T) {
	t.Parallel()

	s := newTokenEnv(t, 0, 0, func(cfg *runnerapi.Config) {
		cfg.Jobs = profileJobs{inner: cfg.Jobs, role: "", args: []string{"tofu", "plan"}}
	})

	status, body := s.sendExchange(s.newExchange(s.runner.handoff(s.work.Operation)))
	if status != http.StatusOK {
		t.Fatalf("session exchange = %d %s, want 200", status, body)
	}

	var got protocol.SessionResponse

	decode(t, body, &got)

	if fmt.Sprint(got.Assignment.Profiles) != "[{app 3}]" {
		t.Errorf("profiles = %v, want the revision of the job", got.Assignment.Profiles)
	}

	for _, step := range got.Assignment.Steps {
		if want := step.Role == string(job.RoleTool); step.TakesValues != want {
			t.Errorf("step %s of the role %s takes values = %t, want %t", step.Name, step.Role, step.TakesValues, want)
		}
	}
}

// TestSessionCredentialsProfileRefused proves that each rule that stops an open
// gives its text, one denial entry and no token.
func TestSessionCredentialsProfileRefused(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		err    error
		reason string
	}{
		{job.ErrSecretsWithheld, "secrets-withheld"},
		{job.ErrGateEnforced, "gate-enforced"},
		{profile.ErrAttachmentAuthority, "profile-refused"},
		{profile.ErrRetracted, "profile-refused"},
		{profile.ErrNotFound, "profile-refused"},
		{profile.ErrFinal, "profile-refused"},
		{profile.ErrNeverStore, "profile-refused"},
		{profile.ErrSecretVariable, "profile-refused"},
		{profile.ErrProvider, "profile-refused"},
		{profile.ErrImportCycle, "profile-refused"},
		{profile.ErrReference, "profile-refused"},
		{profile.ErrLimit, "profile-refused"},
		{profile.ErrInvalid, "profile-refused"},
	} {
		t.Run(c.err.Error(), func(t *testing.T) {
			t.Parallel()

			// The opener answers values with the error, as a port that has a fault does.
			s := newProfileEnv(t, &fakeProfiles{
				values: profileValues(), err: fmt.Errorf("attachment pat-1: %w", c.err), during: nil, calls: nil,
			}, "")

			status, body := s.ask("plan")
			if status != http.StatusForbidden || errorCode(t, body) != protocol.ErrorProfileRefused {
				t.Fatalf("credentials = %d %s, want 403 profile-refused", status, body)
			}

			if !strings.Contains(string(body), "attachment pat-1") {
				t.Errorf("answer = %s, want the text of the rule", body)
			}

			checkNoValue(t, s, body)

			got := refusedEntries(t, s)
			if len(got) != 1 {
				t.Fatalf("denial entries = %d, want 1", len(got))
			}

			checkDenial(t, got[0], s.l.id, string(s.job.ID), c.reason)
		})
	}
}

// TestSessionCredentialsProfileFails proves that a failure of the server, and a
// server with no opener, give no token and do not show the text of the failure.
func TestSessionCredentialsProfileFails(t *testing.T) {
	t.Parallel()

	for name, open := range map[string]*fakeProfiles{
		"the store fails": {values: profileValues(), err: errProfileStore, during: nil, calls: nil},
		"no opener":       nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newProfileEnv(t, open, "")

			status, body := s.ask("plan")
			if status != http.StatusInternalServerError || strings.Contains(string(body), errProfileStore.Error()) {
				t.Fatalf("credentials = %d %s, want 500 with no text of the store", status, body)
			}

			checkNoValue(t, s, body)
		})
	}
}

// TestSessionCredentialsProfileClaimEnds proves that no value leaves the server
// when the claim ends during the open.
func TestSessionCredentialsProfileClaimEnds(t *testing.T) {
	t.Parallel()

	open := &fakeProfiles{values: profileValues(), err: nil, during: nil, calls: nil}
	s := newProfileEnv(t, open, "")
	open.during = func() { s.lapse(s.work.Operation) }

	status, body := s.ask("plan")
	if status != http.StatusConflict || len(open.calls) != 1 {
		t.Fatalf("credentials = %d %s after %d opens, want 409 after 1", status, body, len(open.calls))
	}

	checkNoValue(t, s, body)

	if got := refusedEntries(t, s); len(got) != 1 {
		t.Errorf("denial entries = %d, want 1", len(got))
	}
}

// TestSessionCredentialsProfileHook proves that a step of another role gets
// no token and no value.
func TestSessionCredentialsProfileHook(t *testing.T) {
	t.Parallel()

	open := &fakeProfiles{values: profileValues(), err: nil, during: nil, calls: nil}
	s := newProfileEnv(t, open, job.RoleHook)

	status, body := s.ask("plan")
	if status != http.StatusBadRequest || errorCode(t, body) != protocol.ErrorInvalid || len(open.calls) != 0 {
		t.Fatalf("credentials = %d %s after %d opens, want 400 invalid after 0", status, body, len(open.calls))
	}

	checkNoValue(t, s, body)

	got := refusedEntries(t, s)
	if len(got) != 1 {
		t.Fatalf("denial entries = %d, want 1", len(got))
	}

	checkDenial(t, got[0], s.l.id, string(s.job.ID), "not-tool-step")
}
