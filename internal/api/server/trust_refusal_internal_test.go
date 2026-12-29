package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// errDriverDetail is the cause of a failed read.
var errDriverDetail = errors.New("driver detail")

// TestAFailedProtectionReadShowsNoCause proves that the answer and the audit
// entry of a grant that the server refused after a failed read hold the fixed
// text, and neither the detail of the read nor a missing right of the caller.
func TestAFailedProtectionReadShowsNoCause(t *testing.T) {
	t.Parallel()

	want := access.ErrProtectionUnreadable.Error()
	err := fmt.Errorf("%w %q: %w: %w", access.ErrProtectionUnreadable, "grp-1", identity.ErrDenied,
		errDriverDetail)

	if f, ok := deniedFailure(err); !ok || f.status != http.StatusForbidden || f.message != want {
		t.Errorf("answer = %d %q, want 403 with the fixed text", f.status, f.message)
	}

	if reason := refusalReason(err); reason != want {
		t.Errorf("reason = %q, want the fixed text", reason)
	}
}

// TestTrustRefusalReason proves that a decision that lacks the action and one
// that lacks the reach, and one that an access limit refuses, have their own reason and their own key of the entry.
func TestTrustRefusalReason(t *testing.T) {
	t.Parallel()

	action, actionCause := trustRefusalReason(fmt.Errorf("%w: %w", access.ErrTrustDecisionDenied, identity.ErrDenied))
	reach, reachCause := trustRefusalReason(fmt.Errorf("%w: %w", access.ErrTrustDecisionDenied, access.ErrEscalation))

	limited, limitCause := trustRefusalReason(
		fmt.Errorf("%w: %w: %w", access.ErrTrustDecisionDenied, identity.ErrDenied,
			&gate.RefusalError{Err: gate.ErrLimited, Record: "", Messages: nil, Job: nil}),
	)

	if !strings.Contains(limited, "gate.limited") || limitCause == actionCause || limitCause == reachCause {
		t.Fatalf("reason of a limit = %q, cause = %+v", limited, limitCause)
	}

	if action != reasonTrustDecision || reach != reasonTrustReach || actionCause == reachCause {
		t.Fatalf("reasons = %q %q, causes = %+v %+v", action, reach, actionCause, reachCause)
	}
}
