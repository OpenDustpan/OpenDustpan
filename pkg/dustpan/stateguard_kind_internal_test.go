package dustpan

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// An older credential must not give an ineligible record a person's gate facts.
func TestSubjectRefusesIneligibleStoredPrincipal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		stored   principal.Kind
		request  identity.Kind
		disabled time.Time
		reason   string
	}{
		{"agent labeled person", principal.KindAgent, identity.KindPerson, time.Time{}, "is an agent"},
		{"agent without request kind", principal.KindAgent, "", time.Time{}, "is an agent"},
		{"unknown stored kind", "robot", identity.KindPerson, time.Time{}, `unknown stored kind "robot"`},
		{"missing stored kind", "", identity.KindPerson, time.Time{}, `unknown stored kind ""`},
		{"disabled person", principal.KindPerson, identity.KindPerson, time.Unix(1, 0), "is disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subject := "alice"
			if tc.stored == principal.KindAgent {
				subject = principal.AgentSubject
			}
			reads := &fakePrincipalReads{
				record: principal.Principal{
					CreatedAt: time.Time{}, UpdatedAt: time.Time{}, DisabledAt: tc.disabled, ID: "prn-test",
					Subject: subject, DisplayName: subject, Kind: tc.stored, Source: principal.SourceLocal,
					Namespace: "", GroupCount: 0, BreakGlass: false,
				},
				recordErr: nil, groups: nil, groupsErr: nil, calls: 0,
			}
			p := gatePrincipal(subject, tc.request, identity.CredentialAccessToken)
			s, err := principalSubjects{principals: reads}.Subject(t.Context(), p)
			if !errors.Is(err, identity.ErrDenied) || s.Kind != "" || reads.calls != 0 {
				t.Fatalf("Subject() = %+v, %v, group reads %d, want denial before group lookup", s, err, reads.calls)
			}
			// Only an agent has a kind with no name in the policies. Each other
			// record is refused for what it is.
			if got := errors.Is(err, gate.ErrPrincipalUnsupported); got != (tc.stored == principal.KindAgent) {
				t.Fatalf("Subject() error = %v, says that the kind has no name: %v", err, got)
			}
			if !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("Subject() error = %q, want it to name %q", err, tc.reason)
			}
		})
	}
}
