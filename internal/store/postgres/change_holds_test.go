package postgres_test

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestChangeHoldConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	newHarness := func(t *testing.T) (jobtest.RecorderHarness, func(*testing.T, string) []string) {
		t.Helper()

		r := newRecorderHarness(t, base)

		r.h.Outbox = r.store.Notifications()

		return r.h, func(t *testing.T, unitID string) []string {
			t.Helper()

			return holdRows(t, r.store, unitID)
		}
	}
	jobtest.RunChangeHolds(t, newHarness, storetest.WriteHoldState)
	jobtest.RunHoldState(t, newHarness, storetest.WriteHoldState)
}

func TestChangeHoldStopsTheJobs(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	jobtest.RunHeldUnit(t, func(t *testing.T) (jobtest.RecorderHarness, func(*testing.T, string)) {
		t.Helper()

		r := newRecorderHarness(t, base)

		r.h.Outbox = r.store.Notifications()

		return r.h, func(t *testing.T, statement string) {
			t.Helper()

			_, err := postgres.Pool(r.store).Exec(t.Context(), statement)
			if err != nil {
				t.Fatalf("exec %q: %v", statement, err)
			}
		}
	})
}

func TestUnstoredInstall(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	storetest.RunUnstoredInstall(t, func(t *testing.T) storetest.ChangeHoldWorld {
		t.Helper()
		s, raw := openJobTokenStore(t, base)

		return storetest.ChangeHoldWorld{
			Workspaces: s, Updates: s, Claims: s, EmptyBytes: "''",
			Exec: func(t *testing.T, statement string) {
				t.Helper()
				if _, err := raw.Exec(t.Context(), statement); err != nil {
					t.Fatalf("exec %q: %v", statement, err)
				}
			},
			CountHolds: func(t *testing.T) int {
				t.Helper()
				var n int
				if err := raw.QueryRow(t.Context(), "SELECT COUNT(*) FROM change_holds").Scan(&n); err != nil {
					t.Fatalf("count holds: %v", err)
				}
				return n
			},
		}
	})
}

func TestChangeHoldStopsEachWritePath(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	storetest.RunChangeHoldPaths(t, func(t *testing.T) storetest.ChangeHoldWorld {
		t.Helper()

		s, raw := openJobTokenStore(t, base)

		return storetest.ChangeHoldWorld{
			Workspaces: s, Updates: s, Claims: s, EmptyBytes: "''",
			Exec: func(t *testing.T, statement string) {
				t.Helper()

				if _, err := raw.Exec(t.Context(), statement); err != nil {
					t.Fatalf("exec %q: %v", statement, err)
				}
			},
			CountHolds: func(t *testing.T) int {
				t.Helper()

				var n int
				if err := raw.QueryRow(t.Context(), "SELECT COUNT(*) FROM change_holds").Scan(&n); err != nil {
					t.Fatalf("count the change holds: %v", err)
				}

				return n
			},
		}
	})
}

func TestChangeHoldRestore(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	storetest.RunChangeHoldRestore(
		t,
		func(t *testing.T) (storetest.ChangeHoldRestoreWorld, storetest.ChangeHoldRestoreWorld) {
			t.Helper()

			return holdRestoreWorld(t, base), holdRestoreWorld(t, base)
		},
	)
}

// holdRestoreWorld returns one fresh store of the restore suite.
func holdRestoreWorld(t *testing.T, base string) storetest.ChangeHoldRestoreWorld {
	t.Helper()

	const query = `SELECT job_id, namespace_id, open_code, end_kind FROM change_holds ORDER BY job_id`

	s := open(t, base)

	return storetest.ChangeHoldRestoreWorld{
		Store:      s,
		Jobs:       s.Jobs(),
		Domain:     &holdSwapDomain{jobDomain: &jobDomain{s: s}, Outbox: s.Notifications()},
		Namespaces: s,
		Workspaces: s,
		Exec: func(t *testing.T, statement string) {
			t.Helper()

			if _, err := postgres.Pool(s).Exec(t.Context(), statement); err != nil {
				t.Fatalf("exec %q: %v", statement, err)
			}
		},
		Holds: func(t *testing.T) []storetest.StoredHold {
			t.Helper()

			rows, err := postgres.Pool(s).Query(t.Context(), query)
			if err != nil {
				t.Fatalf("read the change holds: %v", err)
			}

			got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storetest.StoredHold])
			if err != nil {
				t.Fatalf("read the change holds: %v", err)
			}

			return got
		},
	}
}

// holdRows reads the change holds of the unit unitID.
func holdRows(t *testing.T, s *postgres.Store, unitID string) []string {
	t.Helper()

	const text = `SELECT phase || '/' || open_code || '/' || end_kind FROM change_holds WHERE unit_id = $1 ORDER BY phase`

	rows, err := postgres.Pool(s).Query(t.Context(), text, unitID)
	if err != nil {
		t.Fatalf("read the change holds: %v", err)
	}

	defer rows.Close()

	var out []string

	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatalf("scan a change hold: %v", err)
		}

		out = append(out, r)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("read the change holds: %v", err)
	}

	return out
}

// The restore fixture uses the same store for the job and its notifications.
type holdSwapDomain struct {
	*jobDomain
	notify.Outbox
}

func (d *holdSwapDomain) SetHoldSwapFailure(err error) {
	postgres.SetHoldSwapFailure(d.s, err)
}
