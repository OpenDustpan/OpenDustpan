package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/profiletest"
)

func TestProfileConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	profiletest.Run(t, func(t *testing.T) profiletest.Store {
		t.Helper()

		s := open(t, base)

		wrapper := idempotencytest.TestWrapper(t, 1)

		return profiletest.Store{
			Profiles: s.Profiles(), Namespaces: s, Audit: s, Records: s.Idempotency(wrapper),
			Sessions: s.ProfileSessions(), Keys: s,
			Remnants: func(t *testing.T, ns namespace.Name, id profile.ID) int {
				t.Helper()

				n, err := postgres.CountProfileRemnants(t.Context(), s, ns.String(), string(id))
				if err != nil {
					t.Fatal(err)
				}

				return n
			},
			RenameTag: func(t *testing.T, id profile.ID, from, to string) {
				t.Helper()

				err := s.ExecForTest(
					t.Context(),
					"UPDATE profile_tags SET name = $1 WHERE profile_id = $2 AND name = $3",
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
