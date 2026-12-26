package postgres

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/history/historytest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Layer: the checks of the schema. Each statement goes straight to the
// database, as if the adapter and the domain accepted the value.
func TestShredSchemaRefuses(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	historytest.SeedShred(t, s)

	for name, statement := range historytest.ShredSchemaViolations() {
		if _, err := s.pool.Exec(t.Context(), statement); !isCheckViolation(err) {
			t.Errorf("%s = %v, want a check violation", name, err)
		}
	}
}

// TestShredWritesAreOneTransaction makes one statement of each try fail: the
// audit entry, or the update of the target, which then changes no row.
func TestShredWritesAreOneTransaction(t *testing.T) {
	t.Parallel()

	triggers := map[string][]string{
		"the audit entry fails": {
			`CREATE FUNCTION spoil() RETURNS trigger LANGUAGE plpgsql AS
				'BEGIN RAISE EXCEPTION ''injected''; END'`,
			`CREATE TRIGGER spoil BEFORE INSERT ON audit_entries FOR EACH ROW EXECUTE FUNCTION spoil()`,
		},
		"the update changes no row": {
			`CREATE FUNCTION spoil() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END'`,
			`CREATE TRIGGER spoil BEFORE UPDATE ON redaction_targets FOR EACH ROW EXECUTE FUNCTION spoil()`,
		},
	}

	for name, statements := range triggers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)

			historytest.RunShredsUndone(t, s, func(t *testing.T) {
				t.Helper()

				for _, statement := range statements {
					if _, err := s.pool.Exec(t.Context(), statement); err != nil {
						t.Fatalf("make the trigger: %v", err)
					}
				}
			})
		})
	}
}

// TestShredTargetIsLocked checks that a try holds the row of its target from the
// read to the end of the transaction. A requeue does not lock the record, so
// only this lock keeps a requeue from a write between the two.
func TestShredTargetIsLocked(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	r := historytest.SeedShred(t, s)

	ns, err := s.GetNamespace(t.Context(), r.Item.Unit.Namespace)
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	fence := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion}

	err = s.inFencedTx(t.Context(), fence, func(q *db.Queries) error {
		_, _, readErr := shredTx{q: q}.ShredTarget(t.Context(), ns.Name, r.ID, history.LiveTarget)
		if readErr != nil {
			return readErr
		}

		_, lockErr := s.pool.Exec(t.Context(), `SELECT 1 FROM redaction_targets FOR UPDATE NOWAIT`)

		var pgErr *pgconn.PgError
		if !errors.As(lockErr, &pgErr) || pgErr.Code != sqlstateLockNotAvailable {
			t.Errorf("lock of the target during a try = %v, want lock_not_available", lockErr)
		}

		return nil
	})
	if err != nil {
		t.Fatalf("try: %v", err)
	}
}
