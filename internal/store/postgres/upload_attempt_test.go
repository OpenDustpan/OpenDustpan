package postgres_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestUploadAttempts(t *testing.T) {
	t.Parallel()
	s := openUnitStateStore(t)
	exec := func(query string) {
		t.Helper()
		if err := s.ExecForTest(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE FUNCTION refuse_upload() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'failure-canary'; END $$`)
	storetest.CheckUploadAttempts(t, storetest.UploadFixture{
		Store: s, Domain: &jobDomain{s: s}, RunSQL: exec,
		FailInsert: `CREATE TRIGGER refuse_upload AFTER INSERT ON plan_upload_attempts
 FOR EACH ROW EXECUTE FUNCTION refuse_upload()`,
		AuditCount: func() int {
			t.Helper()
			var count int
			err := postgres.Pool(s).
				QueryRow(t.Context(), "SELECT count(*) FROM audit_entries").
				Scan(&count)
			if err != nil {
				t.Fatal(err)
			}
			return count
		},
		Count: func() int {
			t.Helper()
			var count int
			err := postgres.Pool(s).
				QueryRow(t.Context(), "SELECT count(*) FROM plan_upload_attempts").
				Scan(&count)
			if err != nil {
				t.Fatal(err)
			}
			return count
		},
	})
}
