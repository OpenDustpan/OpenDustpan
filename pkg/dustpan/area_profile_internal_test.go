package dustpan

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestProfileStoresAreNeeded proves that a server with a profile store and
// without one of the other stores does not start. It never serves the profile
// routes without attachments: a delete could not see that a unit uses the
// profile.
func TestProfileStoresAreNeeded(t *testing.T) {
	t.Parallel()

	type (
		store       struct{ profile.Store }
		sessions    struct{ profile.Sessions }
		attachments struct{ profile.Attachments }
	)

	for name, row := range map[string]struct {
		want string
		in   profileInputs
	}{
		"no sessions":    {"profile sessions", profileInputs{store: store{}, attachments: attachments{}}},
		"no attachments": {"profile attachments", profileInputs{store: store{}, openSessions: sessions{}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, err := newProfileHandler(row.in)
			if h != nil || !errors.Is(err, ErrMissingOption) || !strings.Contains(err.Error(), row.want) {
				t.Errorf("newProfileHandler() = %v, %v, want ErrMissingOption with %q", h, err, row.want)
			}
		})
	}
}
