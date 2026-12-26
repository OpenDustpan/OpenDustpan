package postgres_test

import (
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestFollowsDeliverySchema(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to test PostgreSQL", envURL)
	}
	_, raw := openJobTokenStore(t, base)
	insert := func(query string, args ...any) string {
		t.Helper()
		_, err := raw.Exec(t.Context(), query, args...)
		if err == nil {
			return ""
		}
		if code, ok := errors.AsType[*pgconn.PgError](err); ok {
			return code.Code
		}
		t.Fatalf("insert delivery: %v", err)
		return ""
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := raw.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
			t.Fatalf("count deliveries: %v", err)
		}
		return n
	}
	storetest.CheckFollowsDeliverySchema(t, insert, count, "23505", "23514")
}
