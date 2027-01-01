package postgres

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// operatorTimeout sets transaction_timeout to value in one place that an operator can use,
// and returns the URL that the store opens.
type operatorTimeout func(t *testing.T, base, value string) string

// alterDatabase runs statement, which has the name of the database as its first value and
// value as the second one, in the database of base.
func alterDatabase(t *testing.T, base, statement, value string) {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(context.WithoutCancel(t.Context())); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	}()

	var name string

	if err = conn.QueryRow(t.Context(), "SELECT current_database()").Scan(&name); err != nil {
		t.Fatalf("read the name of the database: %v", err)
	}

	if _, err = conn.Exec(t.Context(), fmt.Sprintf(statement, pgx.Identifier{name}.Sanitize(), value)); err != nil {
		t.Fatalf("set the value of the operator: %v", err)
	}
}

func operatorTimeouts() map[string]operatorTimeout {
	return map[string]operatorTimeout{
		"the database": func(t *testing.T, base, value string) string {
			t.Helper()
			alterDatabase(t, base, "ALTER DATABASE %s SET transaction_timeout = '%s'", value)

			return base
		},
		// The value is for the role in this database only, so other tests do not get it.
		"the role": func(t *testing.T, base, value string) string {
			t.Helper()
			alterDatabase(t, base, "ALTER ROLE CURRENT_USER IN DATABASE %s SET transaction_timeout = '%s'", value)

			return base
		},
		"the connection string": func(t *testing.T, base, value string) string {
			t.Helper()

			u, err := url.Parse(base)
			if err != nil {
				t.Fatalf("parse the URL: %v", err)
			}

			q := u.Query()
			q.Set("transaction_timeout", value)
			u.RawQuery = q.Encode()

			return u.String()
		},
	}
}

// TestTheSmallerTimeoutWins gives the operator a smaller and a larger transaction_timeout in
// each place. PostgreSQL ends a stalled write at the smaller of that value and the limit
// of the server. The session keeps the value of the operator after a write.
//
// Real time: it proves when PostgreSQL ends the transaction.
func TestTheSmallerTimeoutWins(t *testing.T) {
	t.Parallel()

	base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
	if base == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run")
	}

	values := map[string]time.Duration{"4s": 4 * time.Second, "40s": auditlock.HoldLimit}

	for place, set := range operatorTimeouts() {
		for value, want := range values {
			t.Run(place+" has "+value, func(t *testing.T) {
				t.Parallel()

				fx := newChangeOrderFixture(openStoreURL(t, set(t, pgtest.MigratedURL(t, base), value)))
				checkSessionValue(t, fx, value)
				checkEndOfStalledWrite(t, fx, want)
			})
		}
	}
}

// checkSessionValue runs a write on one connection. The session has the value of the operator
// before and after it.
func checkSessionValue(t *testing.T, fx *changeOrderFixture, value string) {
	t.Helper()

	f := fx.MakeNamespace(t, "acme")

	conn, err := fx.pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	defer conn.Release()

	for _, when := range []string{"before", "after"} {
		var got string

		err = conn.QueryRow(t.Context(), "SELECT current_setting('transaction_timeout')").Scan(&got)
		if err != nil || got != value {
			t.Errorf("transaction_timeout %s the write = %q, %v; want %s", when, got, err, value)
		}

		err = pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error {
			_, lockErr := auditlock.Fence(t.Context(), auditlock.NewOpen(db.New(tx)), f)

			return lockErr
		})
		if err != nil {
			t.Fatalf("the write: %v", err)
		}
	}
}

// checkEndOfStalledWrite stalls two writes: one that ends before want, which commits, and one
// that goes past it, which PostgreSQL ends.
func checkEndOfStalledWrite(t *testing.T, fx *changeOrderFixture, want time.Duration) {
	t.Helper()

	f := fx.MakeNamespace(t, "beta")

	for _, tc := range []struct {
		stall time.Duration
		ends  bool
	}{{want - 2*time.Second, false}, {want + 2*time.Second, true}} {
		err := fx.inFencedUpdateTx(t.Context(), f, func(tx auditlock.Tx) error {
			pause(t.Context(), tc.stall)

			return settle(t.Context(), tx.Queries(), int64(tc.stall/time.Second))
		})

		if tc.ends {
			wantTransactionTimeout(t, err)
		} else if err != nil {
			t.Errorf("a write that stalls for %s = %v, want no error", tc.stall, err)
		}
	}
}
