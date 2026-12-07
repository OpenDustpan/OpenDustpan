package backup

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
)

// mfaCheckNow is the time of the restore in the cases of the factor check.
func mfaCheckNow() time.Time {
	return time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
}

// TestCheckMFAFactorValue sends hostile values straight to the check of the
// table of TOTP factors, as if the schema and the adapters did not refuse
// them. Each refusal is ErrCorrupt, names the table and the column, and does
// not hold the value.
func TestCheckMFAFactorValue(t *testing.T) {
	t.Parallel()

	now := mfaCheckNow()
	rlo := string(rune(0x202e))

	cases := []struct {
		name   string
		column string
		value  any
		ok     bool
	}{
		{name: "a factor ID", column: "id", value: "tot-abc", ok: true},
		{name: "a factor ID with no prefix", column: "id", value: "abc-secret", ok: false},
		{name: "a factor ID with a hidden character", column: "id", value: "tot-" + rlo + "x", ok: false},
		{name: "a factor ID that is too long", column: "id", value: "tot-" + strings.Repeat("a", 125), ok: false},
		{name: "a factor ID that is not text", column: "id", value: int64(7), ok: false},
		{name: "a person ID", column: "person_id", value: "prn-1", ok: true},
		{name: "a person ID with a space", column: "person_id", value: "prn 1", ok: false},
		{name: "a person ID that is empty", column: "person_id", value: "", ok: false},
		{name: "a person ID that is null", column: "person_id", value: nil, ok: false},
		{name: "a sealed secret", column: "sealed", value: []byte{1, 2, 3}, ok: true},
		{name: "an empty sealed secret", column: "sealed", value: []byte{}, ok: false},
		{name: "a sealed secret that is too long", column: "sealed", value: make([]byte, 4097), ok: false},
		{name: "a sealed secret that is text", column: "sealed", value: "c2VjcmV0", ok: false},
		{name: "a pending flag", column: "pending", value: true, ok: true},
		{name: "a pending flag that is null", column: "pending", value: nil, ok: false},
		{name: "a disabled flag that is 2", column: "disabled", value: int64(2), ok: false},
		{name: "a disabled flag", column: "disabled", value: false, ok: true},
		{name: "a last step at the cap", column: "last_step", value: lastStepCap(now), ok: true},
		{name: "a last step above the cap", column: "last_step", value: lastStepCap(now) + 1, ok: false},
		{name: "a last step of 2^62", column: "last_step", value: int64(1) << 62, ok: false},
		{name: "a negative last step", column: "last_step", value: int64(-1), ok: false},
		{name: "a lock end at the cap", column: "locked_until_ms", value: lockEndCapMs(now), ok: true},
		{name: "a lock end above the cap", column: "locked_until_ms", value: lockEndCapMs(now) + 1, ok: false},
		{
			name: "a sign-in lock end above the cap", column: "sign_in_locked_until_ms",
			value: lockEndCapMs(now) + 1, ok: false,
		},
		{name: "a negative sign-in lock end", column: "sign_in_locked_until_ms", value: int64(-5), ok: false},
		{name: "a pending end at the cap", column: "pending_until_ms", value: pendingEndCapMs(now), ok: true},
		{name: "a pending end above the cap", column: "pending_until_ms", value: pendingEndCapMs(now) + 1, ok: false},
		{name: "a pending end that is text", column: "pending_until_ms", value: "1", ok: false},
		{name: "a failure count at the limit", column: "failures", value: int64(100), ok: true},
		{name: "a failure count above the limit", column: "failures", value: int64(101), ok: false},
		{name: "a negative failure count", column: "failures", value: int64(-1), ok: false},
		{name: "a sign-in failure count", column: "sign_in_failures", value: int64(5), ok: true},
		{name: "a negative sign-in failure count", column: "sign_in_failures", value: int64(-1), ok: false},
		{
			name: "a sign-in failure count above the cap", column: "sign_in_failures",
			value: int64(totpSignInFailureCap) + 1, ok: false,
		},
		{name: "a column that is not known", column: "secret", value: "x", ok: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkMFAFactorValueAt(tc.column, tc.value, now)
			if tc.ok {
				if err != nil {
					t.Fatalf("check of %s = %v, want nil", tc.column, err)
				}

				return
			}

			assertFactorRefusal(t, tc.column, tc.value, err)
		})
	}
}

// assertFactorRefusal checks that err, the result of the factor check of
// value in column, is ErrCorrupt with the table and the column first and
// without the value.
func assertFactorRefusal(t *testing.T, column string, value any, err error) {
	t.Helper()

	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("check of %s = %v, want ErrCorrupt", column, err)
	}

	if !strings.HasPrefix(err.Error(), "mfa_totp_factors."+column+": ") {
		t.Errorf("refusal = %q, want the table and the column first", err)
	}

	if leaked := valueText(value); leaked != "" && strings.Contains(err.Error(), leaked) {
		t.Errorf("refusal = %q holds the value %q", err, leaked)
	}
}

// valueText returns the text of a hostile value that a refusal must not
// hold, or "" for a value with no text of its own.
func valueText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case int64:
		if v < 10 && v > -10 {
			return ""
		}

		return strconv.FormatInt(v, 10)
	default:
		return ""
	}
}

// TestCheckOtherValueRunsFactorCheck checks that the reader of a portable
// row runs the check of the table of TOTP factors.
func TestCheckOtherValueRunsFactorCheck(t *testing.T) {
	t.Parallel()

	err := checkPortableValue(TableTOTPFactors, "last_step", int64(1)<<62)
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("check of a last step of 2^62 = %v, want ErrCorrupt", err)
	}

	if err := checkPortableValue(TablePasskeys, "sign_count", int64(1)<<62); err != nil {
		t.Fatalf("check of another table = %v, want nil", err)
	}
}

// TestTOTPLimitsMatchStepUp pins the limits of the factor check to the
// limits of the step-up: a change of the step-up that the check does not
// follow would refuse a real backup or accept a forged one.
func TestTOTPLimitsMatchStepUp(t *testing.T) {
	t.Parallel()

	if totpFailureLimit != stepup.TOTPDisableLimit {
		t.Errorf("failure limit = %d, want the disable limit %d", totpFailureLimit, stepup.TOTPDisableLimit)
	}

	if totpLockDuration < stepup.TOTPLockDuration {
		t.Errorf("lock duration = %v, want at least %v", totpLockDuration, stepup.TOTPLockDuration)
	}

	if totpSignInFailureCap < stepup.TOTPSignInMaxFailures {
		t.Errorf("sign-in failure cap = %d, want at least %d", totpSignInFailureCap, stepup.TOTPSignInMaxFailures)
	}
}
