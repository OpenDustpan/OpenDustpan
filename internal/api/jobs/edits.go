package jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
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
	gitHostDownText    = "The Git host did not answer. Retry the request."
	gitHostRefusedText = "The Git host refused the code location of the unit. Check the connection, the repository " +
		"and the branch of codeLocation in the settings of the unit."
)

// errDeliveryField reports a start body that names the delivery.
var errDeliveryField = errors.New("the request names delivery, which the unit settings give")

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

// namesField reports whether the JSON object raw has the member name. It only
// picks the text of a refused body.
func namesField(raw []byte, name string) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}

	_, ok := fields[name]

	return ok
}

// checkEditBody checks the fields of a body with edits. The settings of the unit
// give the branch, the pool and the delivery, so a caller cannot send a push to a
// different branch, repository or connection.
func checkEditBody(raw []byte, b *startBody) error {
	if b.Edits == nil {
		return nil
	}

	// A repeated key could show one value to a reviewer of the request and
	// write the other one.
	var again startBody
	if err := textbody.Unmarshal(raw, &again, textbody.Object()); err != nil {
		return fmt.Errorf("%w: send one JSON object with no repeated key", errBody)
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
	if errors.Is(err, forge.ErrUnavailable) {
		return problem.RefusedText(gitHostDownText, http.StatusServiceUnavailable, errcode.JobGitHostUnavailable), true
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
