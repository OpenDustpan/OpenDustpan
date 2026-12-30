package backup

import (
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
)

// failedOperation returns an operation with the failure record result.
func failedOperation(result string) durable.Operation {
	var op durable.Operation

	op.Steps = []durable.StepRecord{{Name: restoreRecordFailure, Result: []byte(result), DoneAt: time.Time{}}}

	return op
}

// TestRecordedRestoreFailureOfABadRecord proves that a record that is not
// valid is still a failure, and that its text and code do not reach the row.
func TestRecordedRestoreFailureOfABadRecord(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, result, text, code string }{
		{"empty", ``, unknownRestoreFailureText, ""},
		{"empty object", `{}`, unknownRestoreFailureText, ""},
		{"hidden character", `{"error":"x\u0000y"}`, unknownRestoreFailureText, ""},
		{"invalid UTF-8", `{"error":"x` + "\xff" + `y","code":"restore.blobs-missing"}`, unknownRestoreFailureText, ""},
		{"not JSON", `backup data is corrupt`, unknownRestoreFailureText, ""},
		{"trailing garbage", `{"error":"x"}bad`, unknownRestoreFailureText, ""},
		{"second value", `{"error":"x","code":"restore.blobs-missing"}{}`, unknownRestoreFailureText, ""},
		{"trailing space", `{"error":"x"} `, "x", ""},
		{"no text", `{"error":""}`, unknownRestoreFailureText, ""},
		{"another field", `{"error":"x","state":"succeeded"}`, unknownRestoreFailureText, ""},
		{"line break in the text", `{"error":"x\nforged"}`, unknownRestoreFailureText, ""},
		{
			"text over the limit", `{"error":"` + strings.Repeat("x", maxRestoreFailureText+1) + `"}`,
			unknownRestoreFailureText, "",
		},
		{"unknown code", `{"error":"backup data is corrupt","code":"restore.forged"}`, "backup data is corrupt", ""},
		{
			"valid", `{"error":"backup data is corrupt","code":"restore.blobs-missing"}`, "backup data is corrupt",
			string(CodeBlobsNotBacked),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			failure, failed := recordedRestoreFailure(failedOperation(tc.result))
			if !failed {
				t.Fatal("the record is not read as a failure")
			}

			if stableRestoreText(failure) != tc.text || string(restoreErrorCode(failure)) != tc.code {
				t.Fatalf("failure = %q with the code %q, want %q with %q", failure.Text, failure.Code, tc.text, tc.code)
			}
		})
	}
}

// TestRecordedRestoreFailureWithoutARecord proves that an operation with no
// record did not fail.
func TestRecordedRestoreFailureWithoutARecord(t *testing.T) {
	t.Parallel()

	var op durable.Operation
	if failure, failed := recordedRestoreFailure(op); failed {
		t.Fatalf("failure = %v, want none", failure)
	}
}
