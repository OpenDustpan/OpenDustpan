package runnerapi_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestCheckHelperDenialsNamesTheFailedCheck sends a hostile list to the check
// alone. The HTTP answer of a refused step end is the same for each check, so
// this test reads the error text: it shows which check refused the list. A
// reason with a line break has its own check before the reason enum, and the
// enum refuses the same reason with other text.
func TestCheckHelperDenialsNamesTheFailedCheck(t *testing.T) {
	t.Parallel()

	reasons := []protocol.HelperDeniedReason{
		protocol.HelperDeniedPeer, protocol.HelperDeniedPeerCred, protocol.HelperDeniedRequest,
		protocol.HelperDeniedLimit, protocol.HelperDeniedDeadline,
	}

	six := make([]protocol.HelperDenial, 0, len(reasons)+1)
	for _, r := range reasons {
		six = append(six, protocol.HelperDenial{Reason: r, Count: 1})
	}

	six = append(six, protocol.HelperDenial{Reason: protocol.HelperDeniedPeer, Count: 1})

	tests := []struct {
		name    string
		denials []protocol.HelperDenial
		want    string
	}{
		{"six entries", six, "at most 5 helper denial entries"},
		{"a reason with LF", []protocol.HelperDenial{{Reason: "peer\n", Count: 1}}, "has a line break"},
		{"a reason with CR", []protocol.HelperDenial{{Reason: "peer\r", Count: 1}}, "has a line break"},
		{"an unknown reason", []protocol.HelperDenial{{Reason: "other", Count: 1}}, "is not valid"},
		{"a reason twice", []protocol.HelperDenial{
			{Reason: protocol.HelperDeniedPeer, Count: 1}, {Reason: protocol.HelperDeniedPeer, Count: 1},
		}, "listed twice"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := runnerapi.RunHelperDenialsCheck(tc.denials)
			if !errors.Is(err, runner.ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("RunHelperDenialsCheck = %v, want ErrInvalid with %q", err, tc.want)
			}
		})
	}

	if err := runnerapi.RunHelperDenialsCheck(six[:5]); err != nil {
		t.Fatalf("RunHelperDenialsCheck of 5 entries = %v, want nil", err)
	}
}
