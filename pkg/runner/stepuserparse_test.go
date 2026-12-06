package runner_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
)

// TestParseStepUser checks the tokenizer with one row for each class of the
// table of reasons.
//
// Removal test: remove the tokenizer and read the value with encoding/json,
// and the row with the key groups, the duplicate key and the leading zero pass.
func TestParseStepUser(t *testing.T) {
	t.Parallel()

	none := runner.StepUser{UID: 0, GID: 0}

	tests := []struct {
		name string
		raw  string
		want runner.StepUser
		why  runner.StepUserReason
	}{
		{"a good value", `{"uid": 3000, "gid": 3000}`, runner.StepUser{UID: 3000, GID: 3000}, runner.StepUserOK},
		{"the order gid, uid", `{"gid": 2, "uid": 1}`, runner.StepUser{UID: 1, GID: 2}, runner.StepUserOK},
		{
			"the largest id", `{"uid": 4294967294, "gid": 4294967294}`,
			runner.StepUser{UID: runner.MaxStepID, GID: runner.MaxStepID},
			runner.StepUserOK,
		},
		{"space around", " \n{ \"uid\" : 7 , \"gid\" : 8 }\t", runner.StepUser{UID: 7, GID: 8}, runner.StepUserOK},
		{"null", `null`, none, runner.ReasonStepUserNull},
		{"an empty object", `{}`, none, runner.ReasonStepUserEmpty},
		{"an array", `[3000, 3000]`, none, runner.ReasonStepUserType},
		{"a string", `"3000"`, none, runner.ReasonStepUserType},
		{"no input", ``, none, runner.ReasonStepUserType},
		{"text after the object", `{"uid": 1, "gid": 1} x`, none, runner.ReasonStepUserType},
		{"an object that is not closed", `{"uid": 1, "gid": 1`, none, runner.ReasonStepUserType},
		{
			"a value over 256 bytes", `{"uid": 1, "gid": 1` + strings.Repeat(" ", 300) + `}`,
			none,
			runner.ReasonStepUserType,
		},
		{"a key groups", `{"uid": 1, "gid": 1, "groups": [0]}`, none, runner.ReasonStepUserKeyUnknown},
		{"a key with a backslash", `{"ui\d": 1, "gid": 1}`, none, runner.ReasonStepUserType},
		{"a key twice", `{"uid": 1, "uid": 2, "gid": 1}`, none, runner.ReasonStepUserKeyDuplicate},
		{"a key missing", `{"uid": 3000}`, none, runner.ReasonStepUserKeyMissing},
		{"a nested object", `{"uid": {"n": 1}, "gid": 1}`, none, runner.ReasonStepUserNested},
		{"a nested array", `{"uid": [1], "gid": 1}`, none, runner.ReasonStepUserNested},
		{"a minus sign", `{"uid": -1, "gid": 1}`, none, runner.ReasonStepUserSign},
		{"a plus sign", `{"uid": +1, "gid": 1}`, none, runner.ReasonStepUserSign},
		{"a fraction", `{"uid": 3000.0, "gid": 1}`, none, runner.ReasonStepUserFraction},
		{"an exponent", `{"uid": 3e3, "gid": 1}`, none, runner.ReasonStepUserExponent},
		{"a leading zero", `{"uid": 03000, "gid": 1}`, none, runner.ReasonStepUserLeadingZero},
		{"a string value", `{"uid": "3000", "gid": 1}`, none, runner.ReasonStepUserNotNumber},
		{"a boolean value", `{"uid": true, "gid": 1}`, none, runner.ReasonStepUserNotNumber},
		{"a null value", `{"uid": null, "gid": 1}`, none, runner.ReasonStepUserNotNumber},
		{"4294967295", `{"uid": 4294967295, "gid": 1}`, none, runner.ReasonStepUserRange},
		{
			"a number over 64 bits", `{"uid": 99999999999999999999, "gid": 1}`,
			none,
			runner.ReasonStepUserRange,
		},
		{"user 0", `{"uid": 0, "gid": 3000}`, none, runner.ReasonStepUserInvalid},
		{"group 0", `{"uid": 3000, "gid": 0}`, none, runner.ReasonStepUserInvalid},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, why := runner.ParseStepUser([]byte(tt.raw))
			if why != tt.why || got != tt.want {
				t.Fatalf("ParseStepUser(%q) = %+v, %q, want %+v, %q", tt.raw, got, why, tt.want, tt.why)
			}
		})
	}
}

// TestParseRunAs checks that the grammar of runAs is the grammar of the step
// user, and that runAs accepts user 0 and group 0.
func TestParseRunAs(t *testing.T) {
	t.Parallel()

	if got, why := runner.ParseRunAs([]byte(`{"uid": 0, "gid": 0}`)); why != runner.StepUserOK ||
		got != (runner.StepUser{UID: 0, GID: 0}) {
		t.Fatalf("ParseRunAs(0:0) = %+v, %q, want 0:0", got, why)
	}

	for _, raw := range []string{``, `-1`, `4294967295`, `4294967296`, `"x"`, `3000.0`, `3e3`, `03000`} {
		if _, why := runner.ParseRunAs([]byte(raw)); why == runner.StepUserOK {
			t.Fatalf("ParseRunAs(%q) passed, want a refusal", raw)
		}
	}
}
