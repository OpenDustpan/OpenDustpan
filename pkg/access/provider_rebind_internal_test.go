package access

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// errBrokenDriver is the cause of a failed read.
var errBrokenDriver = errors.New("driver: broken")

// TestProviderReachErrorNamesTheRealCause proves that the refusal says that
// the caller lacks an action only when it does, that a failed read refuses too,
// and that no text holds the cause.
func TestProviderReachErrorNamesTheRealCause(t *testing.T) {
	t.Parallel()

	missing := []HeldAction{{Object: identity.ServerObject(), Action: identity.ActionServerManageSignIn}}

	var holder Reach

	for _, tc := range []struct {
		name  string
		cause error
		want  error
		other error
	}{
		{"a missing action", refuseReach(context.Background(), "prn-zoe", reachCheck{
			holder: holder, target: holder, proof: nil, missing: missing,
		}, nil), ErrProviderReach, ErrProviderReachUnknown},
		{"a failed read", refuseReach(context.Background(), "prn-zoe", reachCheck{
			holder: holder, target: holder, proof: nil, missing: nil,
		}, errBrokenDriver), ErrProviderReachUnknown, ErrProviderReach},
		{"a group with a missing action", groupReachRefusal("grp", missing, nil), ErrProviderReach, ErrProviderReachUnknown},
		{"a group with a failed read", groupReachRefusal("grp", nil, errBrokenDriver), ErrProviderReachUnknown, ErrProviderReach},
		{"another error", errBrokenDriver, ErrProviderReachUnknown, ErrProviderReach},
	} {
		err := error(providerReachError{cause: tc.cause})

		if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, tc.want) || errors.Is(err, tc.other) {
			t.Errorf("%s: %v, want a denial with %v", tc.name, err, tc.want)
		}

		if strings.Contains(err.Error(), "driver") || strings.Contains(err.Error(), "zoe") {
			t.Errorf("%s: %q holds the cause", tc.name, err)
		}
	}
}
