package sqlite_test

import (
	"errors"
	"strconv"
	"testing"

	sqlite3 "github.com/ncruces/go-sqlite3"

	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestFollowsDeliverySchema(t *testing.T) {
	t.Parallel()

	_, raw := openJobTokenStore(t)
	insert := func(query string, args ...any) string {
		t.Helper()
		_, err := raw.ExecContext(t.Context(), query, args...)
		if err == nil {
			return ""
		}
		if code, ok := errors.AsType[sqlite3.ExtendedErrorCode](err); ok {
			return strconv.Itoa(int(code))
		}
		t.Fatalf("insert delivery: %v", err)
		return ""
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := raw.QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
			t.Fatalf("count deliveries: %v", err)
		}
		return n
	}
	storetest.CheckFollowsDeliverySchema(
		t,
		insert,
		count,
		strconv.Itoa(int(sqlite3.CONSTRAINT_PRIMARYKEY)),
		strconv.Itoa(int(sqlite3.CONSTRAINT_CHECK)),
	)
}
