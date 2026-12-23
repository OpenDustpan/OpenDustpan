package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestUploadAttempts(t *testing.T) {
	t.Parallel()
	s := open(t)
	exec := func(query string) {
		t.Helper()
		if err := s.ExecForTest(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}

	storetest.CheckUploadAttempts(t, storetest.UploadFixture{
		Store: s, Domain: &jobDomain{s: s}, RunSQL: exec,
		FailInsert: `CREATE TRIGGER refuse_upload AFTER INSERT ON plan_upload_attempts
 BEGIN SELECT RAISE(FAIL, 'failure-canary'); END`,
		AuditCount: func() int {
			t.Helper()
			var count int
			err := sqlite.DB(s).
				QueryRowContext(t.Context(), "SELECT count(*) FROM audit_entries").
				Scan(&count)
			if err != nil {
				t.Fatal(err)
			}
			return count
		},
		Count: func() int {
			t.Helper()
			var count int
			err := sqlite.DB(s).
				QueryRowContext(t.Context(), "SELECT count(*) FROM plan_upload_attempts").
				Scan(&count)
			if err != nil {
				t.Fatal(err)
			}
			return count
		},
	})
}
