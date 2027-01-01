package groupclaims

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestCoverReasonRefusesAGroupWithNoCheck sends a group with no cover check,
// and a nil check, to coverReason alone. The public path builds a check for
// each planned group, so only an internal test reaches this guard. Each case
// must give a reason, and must not run a check.
func TestCoverReasonRefusesAGroupWithNoCheck(t *testing.T) {
	t.Parallel()

	cases := map[string]map[string]principal.MemberCheck{
		"no check for the group": {},
		"a nil check":            {"g-local": nil},
	}

	var entry audit.Entry

	for name, checks := range cases {
		r := &run{
			tx: nil, e: entry, c: principal.GroupClaims{
				SourceCheck: nil,
				PrincipalID: "", Source: "", SourceID: "", Groups: nil, Present: false,
			},
			protected: nil, protectErr: nil, check: nil, member: "alice", checks: checks, res: nil, fullSync: false,
		}

		if reason := r.coverReason(t.Context(), "g-local"); !strings.HasPrefix(reason, "the member does not cover") {
			t.Errorf("%s: coverReason = %q, want the refusal of the cover rule", name, reason)
		}
	}
}
