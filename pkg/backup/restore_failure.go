package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/durable"
)

// The records of a restore that failed after its swap. They are records of
// the operation that the runner does not run (durable.RecordOnly), so
// RestoreSteps does not list them.
const (
	// restoreRecordFailure holds the decision that the restore failed. It
	// commits before the audit entry, the cleanup and the end of the row, so a
	// worker that takes the restore over ends it failed too.
	restoreRecordFailure = "failure"
	// restoreRecordFailureEnd is the end of the row of that restore. It is not
	// the finish step: an operation whose steps are all recorded ends
	// succeeded.
	restoreRecordFailureEnd = "failure-end"
	// restoreRecordCount is the count of these records.
	restoreRecordCount = 2
)

// maxRestoreFailureText bounds the error text that a worker takes from the
// record of a failure.
const maxRestoreFailureText = 4096

// unknownRestoreFailureText is the error of a restore whose failure record
// does not decode.
const unknownRestoreFailureText = "restore failed"

// restoreFailureError is the decision that a restore failed: the text for its row
// and the code of the refusal, when it has one. It is an error, so that the end
// of the restore keeps it as its cause.
type restoreFailureError struct {
	Text string           `json:"error"`
	Code RestoreErrorCode `json:"code,omitempty"`
	// Checked reports that the restored data passed its checks before the
	// failure.
	Checked bool `json:"checked,omitempty"`
}

// Error implements error.
func (f *restoreFailureError) Error() string {
	return f.Text
}

// recordedRestoreFailure returns the failure that a worker recorded for op,
// and false when no worker recorded one. A record that is not valid is still a
// failure: it never lets a restore end succeeded.
func recordedRestoreFailure(op durable.Operation) (*restoreFailureError, bool) {
	rec, ok := op.Step(restoreRecordFailure)
	if !ok {
		return nil, false
	}

	var out restoreFailureError

	decoder := json.NewDecoder(bytes.NewReader(rec.Result))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&out); err != nil || !validFailureText(out.Text) {
		return &restoreFailureError{Text: unknownRestoreFailureText, Code: "", Checked: false}, true
	}

	if !slices.Contains(RestoreErrorCodes(), out.Code) {
		out.Code = ""
	}

	return &out, true
}

// validFailureText reports whether text can be the error of a restore row.
func validFailureText(text string) bool {
	return text != "" && len(text) <= maxRestoreFailureText && utf8.ValidString(text) &&
		!ident.HasHidden(text)
}

// recordFailure records that the restore of sc failed with failure, under the
// fence of the claim. The caller does it before any other write of the
// failure. A record that exists stays.
func (s *RestoreService) recordFailure(
	ctx context.Context, sc durable.StepContext, failure *restoreFailureError,
) error {
	result, err := json.Marshal(failure)
	if err != nil {
		return fmt.Errorf("encode the failure of a restore: %w", err)
	}

	err = s.operations.RecordStep(ctx, sc.Operation.Claim.Step(restoreRecordFailure), result)
	if err != nil && !errors.Is(err, durable.ErrStepDone) {
		return fmt.Errorf("record the failure of a restore: %w", err)
	}

	return nil
}

// restoredDataOf returns what the restore of op did to the live data. The
// after-apply step holds the checks of the restored data. A failure also
// records that step with the audit entries, so a recorded failure says if the
// checks passed. A failure record that does not decode says that they did not.
func restoredDataOf(op durable.Operation) RestoreData {
	if _, swapped := op.Step(RestoreStepSwap); !swapped {
		return RestoreDataUnchanged
	}

	_, checked := op.Step(RestoreStepAfterApply)
	if failure, failed := recordedRestoreFailure(op); failed {
		checked = failure.Checked
	}

	if checked {
		return RestoreDataChecked
	}

	return RestoreDataUnchecked
}
