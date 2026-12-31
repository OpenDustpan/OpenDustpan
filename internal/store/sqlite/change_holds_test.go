package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestChangeHoldConformance(t *testing.T) {
	t.Parallel()

	newHarness := func(t *testing.T) (jobtest.RecorderHarness, func(*testing.T, string) []string) {
		t.Helper()

		r := newRecorderHarness(t)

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

	jobtest.RunHeldUnit(t, func(t *testing.T) (jobtest.RecorderHarness, func(*testing.T, string)) {
		t.Helper()

		r := newRecorderHarness(t)

		r.h.Outbox = r.store.Notifications()

		return r.h, func(t *testing.T, statement string) {
			t.Helper()

			_, err := sqlite.DB(r.store).ExecContext(t.Context(), statement)
			if err != nil {
				t.Fatalf("exec %q: %v", statement, err)
			}
		}
	})
}

func TestChangeHoldStopsEachWritePath(t *testing.T) {
	t.Parallel()

	storetest.RunChangeHoldPaths(t, func(t *testing.T) storetest.ChangeHoldWorld {
		t.Helper()

		s, raw := openJobTokenStore(t)

		return storetest.ChangeHoldWorld{
			Workspaces: s, Updates: s, Claims: s, EmptyBytes: "x''",
			Exec: func(t *testing.T, statement string) {
				t.Helper()

				if _, err := raw.ExecContext(t.Context(), statement); err != nil {
					t.Fatalf("exec %q: %v", statement, err)
				}
			},
			CountHolds: func(t *testing.T) int {
				t.Helper()

				var n int
				if err := raw.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM change_holds").Scan(&n); err != nil {
					t.Fatalf("count the change holds: %v", err)
				}

				return n
			},
		}
	})
}

func TestUnstoredInstall(t *testing.T) {
	t.Parallel()

	storetest.RunUnstoredInstall(t, func(t *testing.T) storetest.ChangeHoldWorld {
		t.Helper()
		s, raw := openJobTokenStore(t)

		return storetest.ChangeHoldWorld{
			Workspaces: s, Updates: s, Claims: s, EmptyBytes: "x''",
			Exec: func(t *testing.T, statement string) {
				t.Helper()
				if _, err := raw.ExecContext(t.Context(), statement); err != nil {
					t.Fatalf("exec %q: %v", statement, err)
				}
			},
			CountHolds: func(t *testing.T) int {
				t.Helper()
				var n int
				if err := raw.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM change_holds").Scan(&n); err != nil {
					t.Fatalf("count holds: %v", err)
				}
				return n
			},
		}
	})
}

func TestChangeHoldRestore(t *testing.T) {
	t.Parallel()

	storetest.RunChangeHoldRestore(
		t,
		func(t *testing.T) (storetest.ChangeHoldRestoreWorld, storetest.ChangeHoldRestoreWorld) {
			t.Helper()

			return holdRestoreWorld(t), holdRestoreWorld(t)
		},
	)
}

// holdRestoreWorld returns one fresh store of the restore suite.
func holdRestoreWorld(t *testing.T) storetest.ChangeHoldRestoreWorld {
	t.Helper()

	const query = `SELECT job_id, namespace_id, open_code, end_kind FROM change_holds ORDER BY job_id`

	s := open(t)

	return storetest.ChangeHoldRestoreWorld{
		Store:      s,
		Jobs:       s.Jobs(),
		Domain:     &holdSwapDomain{jobDomain: &jobDomain{s: s}, Outbox: s.Notifications()},
		Namespaces: s,
		Workspaces: s,
		Exec: func(t *testing.T, statement string) {
			t.Helper()

			if _, err := sqlite.DB(s).ExecContext(t.Context(), statement); err != nil {
				t.Fatalf("exec %q: %v", statement, err)
			}
		},
		Holds: func(t *testing.T) []storetest.StoredHold {
			t.Helper()

			rows, err := sqlite.DB(s).QueryContext(t.Context(), query)
			if err != nil {
				t.Fatalf("read the change holds: %v", err)
			}

			defer func() {
				if closeErr := rows.Close(); closeErr != nil {
					t.Errorf("close the rows of the change holds: %v", closeErr)
				}
			}()

			var got []storetest.StoredHold

			for rows.Next() {
				var h storetest.StoredHold
				if err := rows.Scan(&h.Job, &h.NamespaceID, &h.OpenCode, &h.EndKind); err != nil {
					t.Fatalf("read a change hold: %v", err)
				}

				got = append(got, h)
			}

			if err := rows.Err(); err != nil {
				t.Fatalf("read the change holds: %v", err)
			}

			return got
		},
	}
}

// holdRows reads the change holds of the unit unitID.
func holdRows(t *testing.T, s *sqlite.Store, unitID string) []string {
	t.Helper()

	const text = `SELECT phase || '/' || open_code || '/' || end_kind FROM change_holds WHERE unit_id = ? ORDER BY phase`

	rows, err := sqlite.DB(s).QueryContext(t.Context(), text, unitID)
	if err != nil {
		t.Fatalf("read the change holds: %v", err)
	}

	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close the rows: %v", err)
		}
	}()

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
	sqlite.SetHoldSwapFailure(d.s, err)
}

//nolint:gocognit // The fixture binds each store callback in one place.
func TestUnstoredRetention(t *testing.T) {
	t.Parallel()

	storetest.RunUnstoredRetention(t, func(t *testing.T) storetest.UnstoredRetentionWorld {
		t.Helper()
		s, raw := openJobTokenStore(t)
		ctx := t.Context()

		return storetest.UnstoredRetentionWorld{
			//nolint:modernize // The explicit embedded literal names the fixture type.
			ChangeHoldWorld: storetest.ChangeHoldWorld{
				Workspaces: s, Updates: s, Claims: s, EmptyBytes: "x''",
				Exec: func(t *testing.T, statement string) {
					t.Helper()
					if _, err := raw.ExecContext(ctx, statement); err != nil {
						t.Fatalf("exec %q: %v", statement, err)
					}
				},
				CountHolds: func(t *testing.T) int {
					t.Helper()
					var n int
					if err := raw.QueryRowContext(ctx, "SELECT COUNT(*) FROM change_holds").Scan(&n); err != nil {
						t.Fatalf("count holds: %v", err)
					}
					return n
				},
			},
			Retention: s,
			SeedItemKey: func(t *testing.T, wsID, id, item string) {
				t.Helper()
				_, err := raw.ExecContext(ctx,
					"INSERT INTO item_keys (id, namespace_id, scope_id, kind, item, wrapper_id, created_at_ms, "+
						"shredded_at_ms, blob_version, blob_size, blob_md5, blob_attempt) VALUES ("+
						"?, (SELECT id FROM namespaces WHERE name = 'acme'), ?, 'unstored-state', ?, 'w', 1, 0, 1, 1, "+
						"x'000102030405060708090a0b0c0d0e0f', 'aaaaaaaaaaaaaaaaaaaa')", id, wsID, item)
				if err != nil {
					t.Fatalf("insert item key %s: %v", id, err)
				}
			},
			Shredded: func(t *testing.T, id string) bool {
				t.Helper()
				var ms int64
				err := raw.QueryRowContext(ctx, "SELECT shredded_at_ms FROM item_keys WHERE id = ?", id).Scan(&ms)
				if err != nil {
					t.Fatalf("read shredded item key %s: %v", id, err)
				}
				return ms != 0
			},
			Reconciled: func(t *testing.T, jobID, attempt, invocation string) (bool, int64) {
				t.Helper()
				var ms int64
				err := raw.QueryRowContext(ctx,
					"SELECT COALESCE(reconciled_at_ms, 0) FROM job_unstored_states WHERE job_id = ? "+
						"AND attempt_id = ? AND invocation_id = ?", jobID, attempt, invocation).Scan(&ms)
				if err != nil {
					return false, 0
				}
				return true, ms
			},
			ReceiptExists: func(t *testing.T, jobID, attempt, invocation string) bool {
				t.Helper()
				var n int
				err := raw.QueryRowContext(ctx, "SELECT COUNT(*) FROM job_unstored_states WHERE job_id = ? "+
					"AND attempt_id = ? AND invocation_id = ?", jobID, attempt, invocation).Scan(&n)
				if err != nil {
					t.Fatalf("count recovery file: %v", err)
				}
				return n != 0
			},
		}
	})
}
