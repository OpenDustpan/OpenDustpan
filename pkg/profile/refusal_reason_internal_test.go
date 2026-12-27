package profile

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestRefusalReasonsAreInTheGuide checks that the guide of the audit log lists each
// reason, and that an audit entry can hold it.
func TestRefusalReasonsAreInTheGuide(t *testing.T) {
	t.Parallel()

	guide, err := os.ReadFile("../../docs/guides/audit-log.md")
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	classes := append(refusalReasons(), refusalClass{nil, reasonSource}, refusalClass{nil, reasonFault})
	for _, class := range classes {
		reason := class.reason
		if !strings.Contains(string(guide), "| `"+reason+"` |") {
			t.Errorf("the guide has no row for %q", reason)
		}

		if err := audit.ValidateReason(reason); err != nil {
			t.Errorf("reason %q: %v", reason, err)
		}
	}
}

// TestRefusalReasonIgnoresTheText gives each class a hostile text. The reason is the
// fixed text of the class, also when the error has a more general class too.
func TestRefusalReasonIgnoresTheText(t *testing.T) {
	t.Parallel()

	for _, class := range refusalReasons() {
		err := fmt.Errorf("hidden-name: %w: s3cret", class.err)
		if got := refusalReason(err); got != class.reason {
			t.Errorf("reason of %v = %q, want %q", class.err, got, class.reason)
		}
	}

	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"a flag":    {&FlagError{Changes: []string{"hidden-name"}}, "refused: a change of a flag needs profile:manage"},
		"a routing": {&RoutingError{Changes: []string{"hidden-name"}, MissingIDs: nil}, refusalReason(identity.ErrDenied)},
		"a source":  {&SourceError{Path: "hidden-name", err: identity.ErrDenied}, reasonSource},
		"a fault":   {fmt.Errorf("hidden-name: %w", os.ErrPermission), reasonFault},
		"a limit":   {fmt.Errorf("%w: %w", ErrInvalid, ErrLimit), "refused: the profile passes a limit"},
	} {
		if got := refusalReason(tc.err); got != tc.want {
			t.Errorf("reason of %s = %q, want %q", name, got, tc.want)
		}
	}
}
