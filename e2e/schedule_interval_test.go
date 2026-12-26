//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/audit"
)

// intervalSchedule is the schedule whose stored interval the step changes, to
// the interval of another version.
const intervalSchedule = "inactivity-disable"

// intervalWait is how long the step waits for a worker to ensure its
// schedules: the longest first delay is 1 minute.
const intervalWait = 2 * time.Minute

// TestBinaryScheduleInterval proves the user path of a changed interval, with
// real servers on one PostgreSQL database. The row holds the interval of
// another version. The next server that starts replaces it, and the operator
// reads the change in the log of that server and in the audit API.
func TestBinaryScheduleInterval(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("the step reads the log of a real server process, so it needs E2E_SERVER=binary")
	}

	if e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL: two servers need one PostgreSQL database")
	}

	ctx := t.Context()
	first := e2e.NewEnv(ctx, t, e2e.NoCLI(), e2e.StorePostgres)

	if first.HAEnabled() {
		t.Skip("the step starts its own servers")
	}

	storeOtherInterval(ctx, t, first)

	second := first.StartPeer(ctx, t, e2e.BuildCurrentBinary(ctx, t, t.TempDir()))

	var entry intervalEntry

	waitUntil(t, "the second server records the changed interval", func() bool {
		var found bool

		entry, found = findIntervalEntry(ctx, t, second)

		return found
	})

	want := []intervalChange{{Old: "7h0m0s", New: "1h0m0s"}}
	if !slices.Equal(entry.Changes, want) || entry.Reason == "" {
		t.Errorf("entry = %+v, want the change %+v and a reason", entry, want)
	}

	for _, text := range []string{
		"this start changed the interval of a schedule for all instances", intervalSchedule, "7h0m0s", "1h0m0s",
		entry.Subject,
	} {
		if len(second.ServerLogHolds(t, text)) == 0 {
			t.Errorf("the log of the second server does not hold %q", text)
		}
	}
}

// storeOtherInterval waits until the server of env made its schedule, and
// then stores the interval of another version in the row.
func storeOtherInterval(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	conn, err := pgx.Connect(ctx, env.DatabaseURL(t))
	if err != nil {
		t.Fatalf("connect to the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(context.WithoutCancel(ctx)); closeErr != nil {
			t.Errorf("close the connection: %v", closeErr)
		}
	}()

	const setInterval = "UPDATE durable_schedules SET interval_ms = $1 WHERE name = $2"

	waitUntil(t, "the first server makes the schedule", func() bool {
		tag, execErr := conn.Exec(ctx, setInterval, (7 * time.Hour).Milliseconds(), intervalSchedule)
		if execErr != nil {
			t.Fatalf("set the interval of another version: %v", execErr)
		}

		return tag.RowsAffected() == 1
	})
}

// findIntervalEntry reads the installation log through the API of env, and
// answers the entry of the changed interval of intervalSchedule.
func findIntervalEntry(ctx context.Context, t *testing.T, env *e2e.Env) (intervalEntry, bool) {
	t.Helper()

	status, body, err := env.ServerAPIStatus(
		ctx, http.MethodGet, "/api/audit/entries?organization=@server&pageSize=200", "",
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("read the entries of the installation = %d, %v: %s", status, err, body)
	}

	var page struct {
		Entries []intervalEntry `json:"entries"`
	}

	if decodeErr := json.Unmarshal([]byte(body), &page); decodeErr != nil {
		t.Fatalf("decode the entries: %v", decodeErr)
	}

	for _, e := range page.Entries {
		if e.Action == audit.ActionChangeScheduleInterval && e.Object == intervalSchedule {
			return e, true
		}
	}

	var none intervalEntry

	return none, false
}

// intervalChange is one change of an audit entry.
type intervalChange struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// intervalEntry holds the fields of an audit entry that the step reads.
type intervalEntry struct {
	Action  string           `json:"action"`
	Object  string           `json:"object"`
	Subject string           `json:"subject"`
	Reason  string           `json:"reason"`
	Changes []intervalChange `json:"changes"`
}

// waitUntil polls done until it reports true, and fails the test after
// intervalWait.
func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), intervalWait)
	defer cancel()

	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()

	for !done() {
		select {
		case <-ctx.Done():
			t.Fatalf("after %s: %s did not happen", intervalWait, what)
		case <-tick.C:
		}
	}
}
