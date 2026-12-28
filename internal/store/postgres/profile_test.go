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

		s, _ := openJobTokenStore(t, base)

		wrapper := idempotencytest.TestWrapper(t, 1)

		return withAttachments(s, profiletest.Store{
			Profiles:             s.Profiles(),
			Namespaces:           s,
			Audit:                s,
			Records:              s.Idempotency(wrapper),
			Sessions:             s.ProfileSessions(),
			Keys:                 s,
			Attachments:          nil,
			PlaceUnit:            nil,
			MoveUnit:             nil,
			NewUnit:              nil,
			DeleteUnit:           nil,
			PurgeUnit:            nil,
			RemakeCollection:     nil,
			InsertAttachmentRow:  nil,
			RunStatement:         nil,
			DropAttachmentChecks: nil,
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
			SetStoredLabel: func(t *testing.T, id profile.ID, key, newKey, newValue string) {
				t.Helper()

				err := s.ExecForTest(
					t.Context(),
					"UPDATE profile_labels SET label_key = $1, label_value = $2 WHERE profile_id = $3 AND label_key = $4",
					newKey,
					newValue,
					string(id),
					key,
				)
				if err != nil {
					t.Fatalf("change the stored label %s: %v", key, err)
				}
			},
			Collation: otherCollation(s),
		})
	})
}

// otherCollation gives the label and source columns of s a collation that
// does not sort by byte.
func otherCollation(s *postgres.Store) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()

		for _, statement := range []string{
			`ALTER TABLE profile_labels
				ALTER COLUMN label_key TYPE text COLLATE "und-x-icu",
				ALTER COLUMN label_value TYPE text COLLATE "und-x-icu"`,
			`ALTER TABLE profile_revision_units
				ALTER COLUMN block TYPE text COLLATE "und-x-icu",
				ALTER COLUMN unit_key TYPE text COLLATE "und-x-icu"`,
		} {
			if err := s.ExecForTest(t.Context(), statement); err != nil {
				t.Fatalf("give the text columns another collation: %v", err)
			}
		}
	}
}
