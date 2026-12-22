package trustrules

import (
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/trustrulesvc"
	"opendustpan.org/opendustpan/pkg/identity"
)

// errStoreDown is an error that is not a denial.
var errStoreDown = errors.New("the store is not available")

// TestCreateFailureReasonNamesOnlyAMissingHold checks that only the denial of
// principal:manage-tokens on the principal names that action in the reason. A
// check that could not run names itself, and a denial without a mark names no
// action.
func TestCreateFailureReasonNamesOnlyAMissingHold(t *testing.T) {
	t.Parallel()

	const principalID = "prn-worker"

	tests := []struct {
		name       string
		err        error
		wantReason string
		wantOK     bool
	}{
		{
			name:       "a denial of principal:manage-tokens",
			err:        fmt.Errorf("make: %w: %w", trustrulesvc.ErrManageTokensDenied, identity.ErrDenied),
			wantReason: "outside the reach of the caller: principal:manage-tokens on principal:" + principalID,
			wantOK:     true,
		},
		{
			name:       "a reach check that could not run",
			err:        fmt.Errorf("make: %w: %w", trustrulesvc.ErrReachUnchecked, identity.ErrDenied),
			wantReason: "the reach check could not run",
			wantOK:     true,
		},
		{
			name:       "an access check that could not run",
			err:        fmt.Errorf("make: %w: %w", trustrulesvc.ErrAccessUnchecked, errStoreDown),
			wantReason: "the access check could not run",
			wantOK:     true,
		},
		{
			name:       "a denial without the mark",
			err:        fmt.Errorf("make: %w", identity.ErrDenied),
			wantReason: "",
			wantOK:     false,
		},
		{
			name:       "an error that is not a denial",
			err:        errStoreDown,
			wantReason: "",
			wantOK:     false,
		},
	}

	for i := range tests {
		tc := &tests[i]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reason, ok := createFailureReason(tc.err, principalID)
			if reason != tc.wantReason || ok != tc.wantOK {
				t.Fatalf("reason = %q, %t; want %q, %t", reason, ok, tc.wantReason, tc.wantOK)
			}
		})
	}
}

// TestWriteFailureReasonOfAnUncheckedStep checks that a fresh step check that
// could not run is a refusal with a fixed reason: the cause stays out of the
// entry.
func TestWriteFailureReasonOfAnUncheckedStep(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("make: %w: %w", trustrulesvc.ErrFreshUnchecked, errStoreDown)

	reason, ok := writeFailureReason(err, "prn-1")
	if !ok || reason != "the check of the fresh step could not run" {
		t.Fatalf("reason = %q, %t; want the fixed reason", reason, ok)
	}
}
