package runnerapi

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
)

// TestTopLevelKeyReasonHostile sends hostile bodies straight to the key check
// of the step user and of runAs, as if the strict decode of the body had let
// them pass.
func TestTopLevelKeyReasonHostile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, body, key string
		want            runner.StepUserReason
	}{
		{"one key", `{"stepUser":{"uid":1,"gid":1}}`, "stepUser", runner.StepUserOK},
		{"no key", `{"release":"v1"}`, "stepUser", runner.StepUserOK},
		{
			"a key twice", `{"stepUser":{"uid":1,"gid":1},"stepUser":{"uid":2,"gid":2}}`, "stepUser",
			runner.ReasonStepUserKeyDuplicate,
		},
		{"a key in another case", `{"StepUser":{"uid":1,"gid":1}}`, "stepUser", runner.ReasonStepUserKeyUnknown},
		{"trailing data", `{"stepUser":{"uid":1,"gid":1}} {"stepUser":null}`, "stepUser", runner.ReasonStepUserType},
		{
			"runAs twice", `{"runAs":{"uid":1,"gid":1},"runAs":{"uid":2,"gid":2}}`, "runAs",
			runner.ReasonStepUserKeyDuplicate,
		},
		{"runAs in another case", `{"RUNAS":{"uid":1,"gid":1}}`, "runAs", runner.ReasonStepUserKeyUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := topLevelKeyReason([]byte(tc.body), tc.key); got != tc.want {
				t.Fatalf("topLevelKeyReason(%q, %q) = %q, want %q", tc.body, tc.key, got, tc.want)
			}
		})
	}
}
