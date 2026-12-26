package jobs

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

// plainTextNotice is in the answer to a start with edits.
const plainTextNotice = "The values of the edits go into git in plain text. Each reader of the repository can see " +
	"them. Put a secret into a profile, not into an edit."

// The values of chosenBy: who chose the delivery of a write-back job.
const (
	chosenBySettings = "unit-settings"
	chosenByRequest  = "request"
)

const (
	tooManyEditsText = "The namespace started too many edits with this Git host connection. Wait one minute, then " +
		"retry the start."
	appLimitText = "The GitHub App of this server used its limit of signed calls for one minute. All " +
		"namespaces of the app share the limit. "
	gitHostDownText    = "The Git host did not answer. Retry the request."
	gitHostRefusedText = "The Git host refused the code location of the unit. Check the connection, the repository " +
		"and the branch of codeLocation in the settings of the unit."
)

// errDeliveryField reports a start body that names the delivery.
var errDeliveryField = errors.New("the request names delivery, which the unit settings give")

// errWriteBackPool marks a write-back that needs a runner pool.
var errWriteBackPool = errors.New("a write-back needs a runner pool for jobs")

// editRequest is the change of one config file. A key with the value null is
// deleted.
type editRequest struct {
	Path string                     `json:"path"`
	Keys map[string]json.RawMessage `json:"keys"`
}

// writeBackResponse tells what a write-back job changes, and never a value.
type writeBackResponse struct {
	Delivery string             `json:"delivery"`
	ChosenBy string             `json:"chosenBy"`
	Files    []editFileResponse `json:"files"`
	// EditsPath is the path of the old and the new values.
	EditsPath string `json:"editsPath"`
}

type editFileResponse struct {
	Path string   `json:"path"`
	Keys []string `json:"keys"`
}

// namesField reports whether the JSON object raw has the member name, in upper or
// lower case, as the decode of the body reads it.
func namesField(raw []byte, name string) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}

	for field := range fields {
		if strings.EqualFold(field, name) {
			return true
		}
	}

	return false
}

// checkEditBody checks the fields of a body with edits. The settings of the unit
// give the branch, the pool and the delivery, so a caller cannot send a push to a
// different branch, repository or connection.
func checkEditBody(raw []byte, b *startBody) error {
	// The decode of the body ignores the case of a name, and it merges a repeated
	// field. So the text of the body decides whether it has edits.
	if b.Edits == nil && !namesField(raw, "edits") {
		return nil
	}

	// A repeated key could show one value to a reviewer of the request and
	// write the other one. This decode refuses it at each level, and a name that
	// differs only in its case.
	var again startBody
	if err := jsonv2.Unmarshal(raw, &again, jsonv2.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf(
			"%w: send one JSON object with no repeated key and with the exact names of the fields",
			errBody,
		)
	}

	for _, f := range []struct {
		name string
		set  bool
	}{
		{"location", b.Location != nil}, {"pool", b.Pool != ""}, {"requiredLabels", len(b.RequiredLabels) > 0},
	} {
		if f.set {
			return fmt.Errorf("%w: a request with edits cannot have the field %s: the settings of the unit give the "+
				"branch and the pool", job.ErrInvalid, f.name)
		}
	}

	if b.Operation != string(job.OperationApply) {
		return fmt.Errorf("%w: a request with edits has the operation %s", job.ErrInvalid, job.OperationApply)
	}

	if len(b.Edits) == 0 || len(b.Edits) > job.MaxEdits {
		return fmt.Errorf("%w: send 1 to %d edits", job.ErrInvalid, job.MaxEdits)
	}

	return nil
}

// withEdits sets the edits and the executor of req from the body.
func withEdits(req job.StartRequest, b *startBody) job.StartRequest {
	if b.Edits == nil {
		return req
	}

	req.Executor = job.ExecutorWriteBack
	req.Edits = make([]job.FileEdit, 0, len(b.Edits))

	for _, e := range b.Edits {
		keys := make(map[string][]byte, len(e.Keys))
		for k, v := range e.Keys {
			keys[k] = []byte(v)
		}

		req.Edits = append(req.Edits, job.FileEdit{Path: e.Path, Keys: keys})
	}

	return req
}

// startActionOf returns the action of the start of req, which a refusal names
// when the error names none.
func startActionOf(req *job.StartRequest) identity.Action {
	if req.Executor == job.ExecutorWriteBack {
		return identity.ActionUnitWriteBack
	}

	return identity.ActionUnitRunPlan
}

// writeBackOf returns what the write-back job j changes, or nil for a different
// job.
func writeBackOf(j *job.Job) *writeBackResponse {
	if j.Spec.Executor != job.ExecutorWriteBack {
		return nil
	}

	out := &writeBackResponse{
		Delivery: string(j.Spec.Delivery), ChosenBy: chosenBySettings,
		Files: make([]editFileResponse, 0, len(j.Spec.Edits)), EditsPath: editsPathOf(j),
	}
	if j.Source == job.SourceSelfService {
		out.ChosenBy = chosenByRequest
	}

	for i := range j.Spec.Edits {
		e := &j.Spec.Edits[i]
		out.Files = append(out.Files, editFileResponse{Path: e.Path, Keys: slices.Sorted(maps.Keys(e.Keys))})
	}

	return out
}

// classifyGitHost maps an error of the Git host at the start of a write-back.
// The texts are fixed: the error can hold text of the Git host.
func classifyGitHost(err error) (problem.Problem, bool) {
	if errors.Is(err, writebacksvc.ErrTooManyStarts) {
		return problem.RefusedText(tooManyEditsText, http.StatusTooManyRequests, errcode.JobTooManyEdits), true
	}

	if errors.Is(err, forge.ErrAppBudget) {
		return withWait(err, problem.RefusedText(appLimitText+retryText(err), http.StatusServiceUnavailable,
			errcode.GitHostAppBudgetSpent)), true
	}

	if errors.Is(err, forge.ErrUnavailable) {
		return withWait(err, problem.RefusedText(gitHostDownText, http.StatusServiceUnavailable,
			errcode.JobGitHostUnavailable)), true
	}

	for _, target := range []error{
		forge.ErrAuth, forge.ErrRefused, forge.ErrNotFound, forge.ErrConnectionNotFound, forge.ErrInvalid,
		forge.ErrUnsupported, forge.ErrTooLarge,
	} {
		if errors.Is(err, target) {
			return problem.RefusedText(gitHostRefusedText, http.StatusConflict, errcode.JobGitHostRefused), true
		}
	}

	return classifyView(err)
}

// maxGitHostWait is the longest wait that an answer gives. A Git host can ask for
// an hour, and a client must come back sooner.
const maxGitHostWait = time.Minute

// withWait returns p with the wait of err in Retry-After, when err has one.
func withWait(err error, p problem.Problem) problem.Problem {
	if wait, ok := forge.RetryAfter(err); ok {
		p.RetryAfter = min(wait, maxGitHostWait)
	}

	return p
}

// retryText tells when to retry the request that err refused.
func retryText(err error) string {
	wait, ok := forge.RetryAfter(err)
	if !ok {
		return "Retry the request later."
	}

	return fmt.Sprintf("Retry the request in %d seconds.", problem.RetryAfterSeconds(min(wait, maxGitHostWait)))
}

// gitHostReason returns the reason for the audit entry of a start that the Git
// host connection or its budget refused, and false for any other error. The
// entry of the Git host service names the server, so this entry names the person.
func gitHostReason(err error) (string, bool) {
	p, ok := classifyGitHost(err)

	switch {
	case !ok || p.Status == http.StatusServiceUnavailable:
		return "", false
	case p.Status == http.StatusTooManyRequests:
		return "too many edits for the Git host connection", true
	default:
		return "the Git host refused the code location of the unit", true
	}
}

// markWriteBack returns err with errWriteBackPool when the start of a write-back
// needs a runner pool.
func markWriteBack(err error, req *job.StartRequest) error {
	if req.Executor == job.ExecutorWriteBack && errors.Is(err, runner.ErrPoolRequired) {
		return fmt.Errorf("%w: %w", errWriteBackPool, err)
	}

	return err
}

// poolFeature returns the feature that needs the runner pool, for the answer.
func poolFeature(err error) string {
	if errors.Is(err, errWriteBackPool) {
		return "write-back"
	}

	return "job-start"
}
