package stepuptest_test

import (
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/stepup/stepuptest"
	"opendustpan.org/opendustpan/internal/testchild"
)

// TestTOTPFakeConformance runs the whole suite against the fake with every
// rule.
func TestTOTPFakeConformance(t *testing.T) {
	t.Parallel()
	stepuptest.RunTOTP(t, func(t *testing.T) stepuptest.TOTPStore {
		t.Helper()
		return newFakeTOTPStore("")
	})
}

// teethRow names a store that breaks one rule, and the case that must fail
// against it. find is a text that only the name of that case has.
type teethRow struct {
	name     string
	mutation string
	find     string
}

func teethRows() []teethRow {
	return []teethRow{
		{name: "no-kind", mutation: "no-kind", find: "a principal that is not a person"},
		{name: "no-exist", mutation: "no-exist", find: "EnrollTOTP: a person that does not exist"},
		{name: "enroll-no-entry", mutation: "enroll-no-entry", find: "EnrollTOTP: a person that does not exist"},
		{name: "keep-caller-sealed", mutation: "keep-caller-sealed", find: "stores and returns the sealed bytes"},
		{name: "return-aliases-sealed", mutation: "return-aliases-sealed", find: "stores and returns the sealed bytes"},
		{
			name:     "enroll-no-validate",
			mutation: "enroll-no-validate",
			find:     "an empty field or a factor that is not pending",
		},
		{name: "enroll-id-reuse", mutation: "enroll-id-reuse", find: "a factor ID that is in use"},
		{name: "enroll-replaces-active", mutation: "enroll-replaces-active", find: "a pending factor does not replace"},
		{name: "confirm-no-entry", mutation: "confirm-no-entry", find: "a confirm makes the pending factor active"},
		{
			name:     "confirm-expiry-inclusive",
			mutation: "confirm-expiry-inclusive",
			find:     "a confirm after the pending expiry",
		},
		{name: "confirm-any-step", mutation: "confirm-any-step", find: "a confirm with a step below 1"},
		{name: "confirm-forgets-step", mutation: "confirm-forgets-step", find: "the code of a confirm works once"},
		{name: "confirm-no-bump", mutation: "confirm-no-bump", find: "a confirm adds 1 to the session generation"},
		{
			name:     "confirm-any-generation",
			mutation: "confirm-any-generation",
			find:     "a confirm that expects another session generation",
		},
		{name: "confirm-any-pending", mutation: "confirm-any-pending", find: "a confirm with no pending factor"},
		{name: "totp-returns-pending", mutation: "totp-returns-pending", find: "a person with no active factor"},
		{
			name:     "accept-no-consume",
			mutation: "accept-no-consume",
			find:     "an accept of a consumed reservation fails with ErrUsed",
		},
		{name: "begin-same-id", mutation: "begin-same-id", find: "records a reservation with an ID"},
		{name: "accept-trusts-id", mutation: "accept-trusts-id", find: "an accept with a fabricated reservation"},
		{
			name:     "accept-ignores-consumed",
			mutation: "accept-ignores-consumed",
			find:     "an accept of a consumed reservation",
		},
		{
			name:     "accept-ignores-expiry",
			mutation: "accept-ignores-expiry",
			find:     "an accept after the expiry of the reservation",
		},
		{
			name:     "accept-not-higher-resets",
			mutation: "accept-not-higher-resets",
			find:     "a step that is not higher consumes the reservation",
		},
		{name: "accept-refuses-locked", mutation: "accept-refuses-locked", find: "a lock that the same attempt set"},
		{
			name:     "accept-refuses-locked-b",
			mutation: "accept-refuses-locked",
			find:     "a lock that a concurrent attempt set",
		},
		{name: "disabled-accept-ok", mutation: "disabled-accept-ok", find: "disabled factor with a stale reservation"},
		{name: "disabled-accept-ok-b", mutation: "disabled-accept-ok", find: "the attempt that disabled the factor"},
		{
			name:     "disabled-checked-last",
			mutation: "disabled-checked-last",
			find:     "disabled factor with a consumed reservation",
		},
		{
			name:     "disabled-checked-last-b",
			mutation: "disabled-checked-last",
			find:     "disabled factor with an expired reservation",
		},
		{
			name:     "stale-reservation-ok",
			mutation: "stale-reservation-ok",
			find:     "ends the reservations of the earlier factor",
		},
		{
			name:     "stale-reservation-ok-b",
			mutation: "stale-reservation-ok",
			find:     "an accept after a reset or a new active factor",
		},
		{name: "accept-earlier-ok", mutation: "accept-earlier-ok", find: "an earlier step than the last accepted step"},
		{name: "accept-race", mutation: "accept-race", find: "two accepts at the same time"},
		{name: "begin-no-count", mutation: "begin-no-count", find: "each begun attempt counts as a failure"},
		{
			name:     "begin-lockout-unchecked",
			mutation: "begin-lockout-unchecked",
			find:     "an attempt with a lockout entry of another scope",
		},
		{
			name:     "lock-end-inclusive",
			mutation: "lock-end-inclusive",
			find:     "wrong codes in a row lock the factor until the lockout ends",
		},
		{name: "no-lock", mutation: "no-lock", find: "wrong codes in a row lock the factor until the lockout ends"},
		{
			name:     "begin-lock-ignored",
			mutation: "begin-lock-ignored",
			find:     "an attempt after the lock limit fails with ErrLocked",
		},
		{
			name:     "begin-counts-refused",
			mutation: "begin-counts-refused",
			find:     "an attempt after the lock limit fails with ErrLocked",
		},
		{name: "no-disable", mutation: "no-disable", find: "wrong codes up to the upper limit disable"},
		{
			name:     "begin-disable-ignored",
			mutation: "begin-disable-ignored",
			find:     "an attempt after the upper limit fails with ErrDisabled",
		},
		{name: "begin-race", mutation: "begin-race", find: "concurrent attempts never pass"},
		{name: "accept-keeps-count", mutation: "accept-keeps-count", find: "a good code sets the failure count to 0"},
		{
			name:     "reset-no-delete",
			mutation: "reset-no-delete",
			find:     "a reset deletes the active and the pending factor",
		},
		{
			name:     "signin-no-set-step",
			mutation: "signin-no-set-step",
			find:     "a higher step passes and sets the last step",
		},
		{name: "signin-equal-ok", mutation: "signin-equal-ok", find: "an equal or lower step fails with ErrUsed"},
		{
			name:     "signin-no-active-check",
			mutation: "signin-no-active-check",
			find:     "AcceptSignInStep: a factor that is not active fails",
		},
		{
			name:     "fail-no-active-check",
			mutation: "fail-no-active-check",
			find:     "a failed check on a factor that is not active",
		},
		{
			name:     "signin-counts-stepup",
			mutation: "signin-counts-stepup",
			find:     "the failure count, the lock and the disable stay as they were",
		},
		{name: "signin-race", mutation: "signin-race", find: "two calls at the same time with one step"},
		{
			name:     "signin-lock-six",
			mutation: "signin-lock-six",
			find:     "the fifth failed check across five pending sign-ins",
		},
		{name: "signin-locked-ok", mutation: "signin-locked-ok", find: "a locked factor refuses a good code"},
		{
			name:     "fail-locked-extends",
			mutation: "fail-locked-extends",
			find:     "a failed check while locked counts nothing",
		},
		{name: "signin-lock-end-inclusive", mutation: "signin-lock-end-inclusive", find: "the lock ends"},
		{
			name:     "signin-success-keeps-count",
			mutation: "signin-success-keeps-count",
			find:     "a success sets the sign-in count to 0",
		},
		{
			name:     "signin-success-resets-stepup",
			mutation: "signin-success-resets-stepup",
			find:     "a step-up lock does not change the sign-in count",
		},
		{
			name:     "signin-disabled-ok",
			mutation: "signin-disabled-ok",
			find:     "a factor that the step-up failures disabled refuses",
		},
		{name: "signin-foreign-ok", mutation: "signin-foreign-ok", find: "AcceptSignInStep: an entry of another scope"},
		{
			name:     "refusal-no-entry",
			mutation: "refusal-no-entry",
			find:     "AcceptStep: a reservation that is not found or is expired",
		},
		{
			name:     "refusal-no-entry-b",
			mutation: "refusal-no-entry",
			find:     "AcceptStep: a consumed reservation or a step that is not higher",
		},
		{name: "id-unchecked", mutation: "id-unchecked", find: "BeginTOTPAttempt: a person ID that is not valid"},
		{
			name:     "id-unchecked-b",
			mutation: "id-unchecked",
			find:     "AcceptSignInStep: a person ID or a factor ID that is not valid fails",
		},
		{
			name:     "id-unchecked-c",
			mutation: "id-unchecked",
			find:     "FailSignInStep: a person ID or a factor ID that is not valid fails",
		},
		{name: "remove-any-factor", mutation: "remove-any-factor", find: "a remove of another factor"},
		{name: "remove-any-generation", mutation: "remove-any-generation", find: "a remove that expects another"},
		{name: "remove-takes-pending", mutation: "remove-takes-pending", find: "a remove deletes the active factor"},
		{name: "remove-no-bump", mutation: "remove-no-bump", find: "a remove deletes the active factor"},
		{name: "remove-id-unchecked", mutation: "remove-id-unchecked", find: "RemoveTOTP: an ID that is not valid"},
		{name: "reset-id-unchecked", mutation: "reset-id-unchecked", find: "ResetTOTP: a person ID that is not valid"},
		{
			name:     "accept-entry-late",
			mutation: "accept-entry-late",
			find:     "AcceptStep: a refusal entry of another scope fails",
		},
		{name: "accept-trusts-id-b", mutation: "accept-trusts-id", find: "a copy of a live reservation"},
		{
			name:     "id-before-entry",
			mutation: "id-before-entry",
			find:     "AcceptSignInStep: a person ID or a factor ID that is not valid, with an entry",
		},
		{
			name:     "id-before-entry-b",
			mutation: "id-before-entry",
			find:     "FailSignInStep: a person ID or a factor ID that is not valid, with an entry",
		},
		{name: "id-before-entry-c", mutation: "id-before-entry", find: "AcceptStep: a reservation with a person ID"},
		{
			name:     "fail-entry-late",
			mutation: "fail-entry-late",
			find:     "FailSignInStep: a refusal or a lockout entry of another scope",
		},
		{name: "fail-no-count-entry", mutation: "fail-no-count-entry", find: "a wrong code appends one refusal entry"},
		{name: "fail-no-rollback", mutation: "fail-no-rollback", find: "a lockout entry whose append fails"},
	}
}

// caseNamed returns the one case name of the suite that has the text find.
func caseNamed(t *testing.T, find string) string {
	t.Helper()
	var found []string
	for _, n := range stepuptest.TOTPCaseNames() {
		if strings.Contains(n, find) {
			found = append(found, n)
		}
	}
	if len(found) != 1 {
		t.Fatalf("cases with the text %q = %d, want 1", find, len(found))
	}
	return found[0]
}

// TestTOTPCasesHaveTeeth shows that a case fails against a store that breaks
// the rule of the case. The child process runs the case against the broken
// store, and the test fails when the case passes there.
func TestTOTPCasesHaveTeeth(t *testing.T) {
	t.Parallel()
	for _, row := range teethRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if os.Getenv(totpFake) == row.name {
				stepuptest.CheckTOTPCase(t, caseNamed(t, row.find), func(t *testing.T) stepuptest.TOTPStore {
					t.Helper()
					return newFakeTOTPStore(row.mutation)
				})
				return
			}
			caseNamed(t, row.find)
			out, err := testchild.Run(t, "^TestTOTPCasesHaveTeeth$/^"+row.name+"$", totpFake+"="+row.name)
			if err == nil {
				t.Fatalf("the case passed against the %s store, want a failure", row.name)
			}
			if !strings.Contains(out, "--- FAIL: "+t.Name()+"/") {
				t.Fatalf("the child output does not show the case failing:\n%s", out)
			}
		})
	}
}
