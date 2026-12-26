package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestUpdateJobClaimConformance(t *testing.T) {
	t.Parallel()

	storetest.RunUpdateJobClaim(t, func(t *testing.T) storetest.UpdateJobClaimWorld {
		t.Helper()

		s, raw := openJobTokenStore(t)

		return storetest.UpdateJobClaimWorld{
			Updates: s, Jobs: s.Jobs(), Durable: s.DurableOperationsPort(), Race: nil,
			Exec: func(t *testing.T, statement string) {
				t.Helper()

				if _, err := raw.ExecContext(t.Context(), statement); err != nil {
					t.Fatalf("exec %q: %v", statement, err)
				}
			},
		}
	})
}
