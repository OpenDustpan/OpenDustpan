package backup

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/localuser"
)

// errOtherCause is a cause that no rule gives.
var errOtherCause = errors.New("other")

// TestRestoreRefusalOfTheSignInPath proves that a swap that the rule of a
// sign-in path refused stores the text of the rule, not the generic text of a
// corrupt backup, and that the end entry of the restore names the rule. Any
// other cause gives no reason.
func TestRestoreRefusalOfTheSignInPath(t *testing.T) {
	t.Parallel()

	cause := fmt.Errorf("apply staged data: check the sign-in path of the restored data: %w: %w",
		localuser.ErrNoSignInPath, ErrCorrupt)

	if got := sanitizeRestoreError(cause); got != localuser.ErrNoSignInPath.Error() {
		t.Fatalf("stored text = %q, want the text of the rule", got)
	}

	reason := endReasonOf(cause)
	if !strings.Contains(reason.text, localuser.ErrNoSignInPath.Error()) || !reason.denied {
		t.Fatalf("reason = %+v, want the text of the rule and a denial", reason)
	}

	none := endReason{text: "", denied: false}

	if got := endReasonOf(fmt.Errorf("apply: %w", ErrCorrupt)); got != none {
		t.Fatalf("reason of a plain corrupt backup = %+v, want none", got)
	}

	if got := endReasonOf(errOtherCause); got != none {
		t.Fatalf("reason of another cause = %+v, want none", got)
	}
}

// TestSwapDecisionCarriesTheSignInPath proves that the service puts the rule
// of its configuration in each swap decision, so the store applies it, and
// that the record of the swap does not hold it.
func TestSwapDecisionCarriesTheSignInPath(t *testing.T) {
	t.Parallel()

	path := signinpath.New(true, nil)
	s := new(RestoreService)
	s.guard = path

	d := s.swapDecision(t.Context(), restoreInput{
		ID: "", BackupID: "", PreBackupID: "", CheckOnly: false, Force: false, RequestedBy: "",
		KeepAccessTables: false,
	})
	if d.Guard != path {
		t.Fatalf("decision rule = %+v, want the rule of the configuration", d.Guard)
	}

	got, err := DecodeRestoreSwapDecision(EncodeRestoreSwap(KeepAccessResult{ExpiredUpdateLeases: 0}, d))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	if got.Guard != nil {
		t.Fatalf("recorded rule = %+v, want none", got.Guard)
	}
}
