package sqlite_test

import (
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/profiletest"
)

func TestProfileConformance(t *testing.T) {
	t.Parallel()

	profiletest.Run(t, func(t *testing.T) profiletest.Store {
		t.Helper()

		path := filepath.Join(t.TempDir(), "dustpan.db")
		copyTemplate(t, path)

		s := openPath(t, path)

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

				return profileRemnants(t, path, ns, id)
			},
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
			SetStoredLabel: func(t *testing.T, id profile.ID, key, newKey, newValue string) {
				t.Helper()

				err := s.ExecForTest(
					t.Context(),
					"UPDATE profile_labels SET label_key = ?, label_value = ? WHERE profile_id = ? AND label_key = ?",
					newKey,
					newValue,
					string(id),
					key,
				)
				if err != nil {
					t.Fatalf("change the stored label %s: %v", key, err)
				}
			},
			// SQLite compares text by byte unless a column names another
			// collation, and the schema names none.
			Collation: nil,
		})
	})
}

// profileRemnantsQuery counts the rows that name one profile of one
// namespace, by the name of the namespace: the profile row, its revisions,
// its sources, its reads, the reads that name it and its open sessions.
const profileRemnantsQuery = `
WITH ns AS (SELECT id FROM namespaces WHERE name = ?1)
SELECT
  (SELECT COUNT(*) FROM profiles WHERE namespace_id = (SELECT id FROM ns) AND id = ?2) +
  (SELECT COUNT(*) FROM profile_revisions WHERE namespace_id = (SELECT id FROM ns) AND profile_id = ?2) +
  (SELECT COUNT(*) FROM profile_revision_units WHERE namespace_id = (SELECT id FROM ns) AND profile_id = ?2) +
  (SELECT COUNT(*) FROM profile_references WHERE namespace_id = (SELECT id FROM ns)
     AND (profile_id = ?2 OR target_id = ?2)) +
  (SELECT COUNT(*) FROM profile_open_sessions WHERE namespace_id = (SELECT id FROM ns) AND root_profile_id = ?2) +
  (SELECT COUNT(*) FROM profile_tags WHERE namespace_id = (SELECT id FROM ns) AND profile_id = ?2) +
  (SELECT COUNT(*) FROM profile_labels WHERE namespace_id = (SELECT id FROM ns) AND profile_id = ?2) +
  (SELECT COUNT(*) FROM profile_retractions WHERE namespace_id = (SELECT id FROM ns) AND profile_id = ?2)`

// profileRemnants runs profileRemnantsQuery on a raw handle of the database
// at path.
func profileRemnants(t *testing.T, path string, ns namespace.Name, id profile.ID) int {
	t.Helper()

	conn, err := openRawDB(path)
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close raw database: %v", closeErr)
		}
	}()

	var n int
	if err = conn.QueryRowContext(t.Context(), profileRemnantsQuery, ns.String(), string(id)).Scan(&n); err != nil {
		t.Fatalf("count the rows of profile %s: %v", id, err)
	}

	return n
}
