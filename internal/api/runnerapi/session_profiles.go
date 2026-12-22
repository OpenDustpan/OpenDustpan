package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// JobProfiles opens the profiles of a job for one of its steps.
type JobProfiles interface {
	// OpenJobProfiles opens the profiles that j fixed at its start, for the step
	// step of the phase phase. It checks the code location, the ref and the gates
	// of j again before it opens. It returns job.ErrSecretsWithheld,
	// job.ErrGateEnforced and the errors of profile.Service.OpenForJob. An error
	// answers no value, and names none. by holds who asks, for the audit entry.
	OpenJobProfiles(ctx context.Context, by audit.Entry, j *job.Job, phase job.PhaseKind, step string,
	) (profile.JobValues, error)
}

// Reason codes of the denial entries of the profiles of a step.
const (
	reasonNotToolStep     = "not-tool-step"
	reasonProfileRefused  = "profile-refused"
	reasonSecretsWithheld = "secrets-withheld"
	reasonGateEnforced    = "gate-enforced"
)

// errProfileRefused reports a rule that stops the open of the profiles of a job.
// Its answer holds the text of the rule, which names the attachment, the profile
// or the export, and never a value.
var errProfileRefused = errors.New("the server gives the step no profile")

// profileRefusals are the errors that an open for a job returns for a rule.
// Each other error is a failure of the server, and its text stays in the log.
func profileRefusals() []error {
	return []error{
		profile.ErrAttachmentAuthority, profile.ErrRetracted, profile.ErrNotFound, profile.ErrFinal,
		profile.ErrNeverStore, profile.ErrSecretVariable, profile.ErrProvider, profile.ErrImportCycle,
		profile.ErrReference, profile.ErrLimit, profile.ErrInvalid,
	}
}

// openProfiles opens the profiles of the job for its step. A job with no profile
// gets nothing.
func (h *Handler) openProfiles(r *http.Request, in *issueInput) (profile.JobValues, *credentialsFailure) {
	var none profile.JobValues

	if len(in.job.Spec.Profiles) == 0 {
		return none, nil
	}

	jobID := string(in.job.ID)

	// Fail closed: the job needs its profiles, so it never runs without them.
	if h.profiles == nil {
		return none, &credentialsFailure{
			err: errors.New("this server opens no profile for a job"), job: jobID, reason: "",
		}
	}

	rule := runner.AuditRules()[runner.EventCredentialsIssued]
	by := h.entry(r, in.phase.claim.Fence.Namespace, in.sess.ID, rule, h.now())
	phase := in.job.Phases[in.phase.claim.Phase].Kind

	got, err := h.profiles.OpenJobProfiles(r.Context(), by, in.job, phase, in.step.Name)
	if err == nil {
		return got, nil
	}

	reason := ""

	switch {
	case errors.Is(err, job.ErrSecretsWithheld):
		reason = reasonSecretsWithheld
	case errors.Is(err, job.ErrGateEnforced):
		reason = reasonGateEnforced
	case slices.ContainsFunc(profileRefusals(), func(e error) bool { return errors.Is(err, e) }):
		reason = reasonProfileRefused
	default:
		return none, &credentialsFailure{err: fmt.Errorf("open the profiles: %w", err), job: jobID, reason: ""}
	}

	return none, &credentialsFailure{err: fmt.Errorf("%w: %w", errProfileRefused, err), job: jobID, reason: reason}
}

// checkToolStep refuses a step that is not of the role tool. The launcher asks
// for a tool step only. This check does not rely on it, because a hook runs code
// that the profile and the job token are not for.
func checkToolStep(j *job.Job, st *job.Step) *credentialsFailure {
	if st.Role == job.RoleTool {
		return nil
	}

	return &credentialsFailure{
		err: fmt.Errorf("%w: only a step of the role tool gets credentials", runner.ErrInvalid),
		job: string(j.ID), reason: reasonNotToolStep,
	}
}

// addProfiles puts the values of the profiles into the answer.
func addProfiles(out *protocol.CredentialsResponse, v *profile.JobValues) {
	for i := range v.Files {
		out.Files = append(out.Files, protocol.CredentialFile{
			Name: v.Files[i].Name, Content: v.Files[i].Content, PathVariable: v.Files[i].Variable,
		})
	}

	for _, name := range slices.Sorted(maps.Keys(v.Variables)) {
		out.Variables = append(out.Variables, protocol.CredentialVariable{Name: name, Value: v.Variables[name]})
	}

	out.Values, out.Secrets = v.Values, v.Secrets
}

// classifyProfile answers a refused open with the text of its rule. It must run
// before the other classes, because the refusal of an authority is also a denial.
func classifyProfile(err error) (int, protocol.Error, bool) {
	var none protocol.Error

	if !errors.Is(err, errProfileRefused) {
		return 0, none, false
	}

	// Defense in depth: openProfiles sets errProfileRefused for these errors only.
	// This check stays so that a new caller cannot answer the text of a store.
	known := append(profileRefusals(), job.ErrSecretsWithheld, job.ErrGateEnforced)
	if !slices.ContainsFunc(known, func(e error) bool { return errors.Is(err, e) }) {
		return http.StatusForbidden, protocol.Error{
			Code: protocol.ErrorProfileRefused, Message: errProfileRefused.Error(), Supported: "",
		}, true
	}

	return http.StatusForbidden, protocol.Error{
		Code: protocol.ErrorProfileRefused, Message: err.Error(), Supported: "",
	}, true
}

