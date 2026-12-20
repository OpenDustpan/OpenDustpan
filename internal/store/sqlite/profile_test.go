package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/profiletest"
)

func TestProfileConformance(t *testing.T) {
	t.Parallel()

	profiletest.Run(t, func(t *testing.T) profiletest.Store {
		t.Helper()

		s := open(t)

		wrapper := idempotencytest.TestWrapper(t, 1)

		return profiletest.Store{
			Profiles: s.Profiles(), Namespaces: s, Audit: s, Records: s.Idempotency(wrapper),
			Sessions: s.ProfileSessions(),
			RenameTag: func(t *testing.T, id profile.ID, from, to string) {
				t.Helper()

				err := s.ExecForTest(
					t.Context(),
					"UPDATE profile_tags SET name = ? WHERE profile_id = ? AND name = ?",
					to,
					string(id),
					from,
				)
				if err != nil {
					t.Fatalf("rename the stored tag %s: %v", from, err)
				}
			},
		}
	})
}
