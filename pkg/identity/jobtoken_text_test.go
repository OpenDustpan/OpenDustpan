package identity_test

import (
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestJobTokenRefusalText proves that the answer to a refused job token names the
// job token, the action and one next step, and never the person or the unit. An
// error that is no refusal of a job token gives no text, so a person never reads
// that a job token is the reason.
func TestJobTokenRefusalText(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "secret-namespace", "secret-unit")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	denial := &identity.DeniedError{Subject: "secret-person", Action: identity.ActionUnitManageAccess, Object: unit}
	encrypt := &identity.DeniedError{Subject: "secret-person", Action: identity.ActionUnitEncrypt, Object: unit}
	step := "outside the job with your own access token."

	for _, tc := range []struct {
		name string
		err  error
		want []string
	}{
		{"an action", fmt.Errorf("%w: %w", identity.ErrJobTokenPhase, denial), []string{"job token", "unit:manage-access", step}},
		{
			"an action of the apply phase", fmt.Errorf("%w: %w", identity.ErrJobTokenPhase, encrypt),
			[]string{"job token", "unit:encrypt", "only in its apply phase"},
		},
		{"a canceling job", fmt.Errorf("%w: %w", identity.ErrJobCanceling, denial), []string{"job token", "canceling"}},
		{"no action", identity.ErrJobTokenPhase, []string{"job token may not do this", step}},
		{"a write", fmt.Errorf("write: %w", identity.ErrJobTokenWrite), []string{"job token", "started itself", step}},
		{"another unit", fmt.Errorf("%w: %w", identity.ErrJobTokenOtherUnit, denial), []string{"one unit only"}},
		{"a denial of a person", denial, nil},
		{"an ended job token", identity.ErrJobTokenEnded, nil},
		{"another error", identity.ErrJobNotFound, nil},
		{"no error", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := identity.JobTokenRefusalText(tc.err)
			if (got == "") != (tc.want == nil) || strings.Contains(got, "secret-") {
				t.Fatalf("text = %q, want parts %q and no name", got, tc.want)
			}

			for _, part := range tc.want {
				if !strings.Contains(got, part) {
					t.Errorf("text = %q, want it to hold %q", got, part)
				}
			}
		})
	}
}
