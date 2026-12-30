package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// withOneConn returns dbURL for a pool of one connection.
func withOneConn(t *testing.T, dbURL string) string {
	t.Helper()

	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatalf("parse the database URL: %v", err)
	}

	q := u.Query()
	q.Set("pool_max_conns", "1")
	u.RawQuery = q.Encode()

	return u.String()
}

// slotCalls are the two ways of the store to take a connection from the pool.
func slotCalls(pool *pgxpool.Pool) map[string]func(ctx context.Context) error {
	rt := roundTrip{deadline: shortDeadline, watch: nil, readOnlyTx: false, full: poolFull(pool)}

	return map[string]func(ctx context.Context) error{
		"transaction": func(ctx context.Context) error {
			tx, err := guardedPool{pool: pool, rt: rt}.Begin(ctx)
			if err != nil {
				return err
			}

			return tx.Rollback(ctx)
		},
		"statement": func(ctx context.Context) error {
			var n int

			return guardedDB{inner: pool, rt: rt}.QueryRow(ctx, "SELECT 1").Scan(&n)
		},
	}
}

// checkCapacity fails unless err says that the database has no free
// connection, which is no gap.
func checkCapacity(t *testing.T, name string, err error) {
	t.Helper()

	var unavailable *storeerr.Error
	if !errors.As(err, &unavailable) || unavailable.Class() != storeerr.Capacity ||
		errors.Is(err, namespace.ErrUnreachable) {
		t.Errorf("%s = %v, want a capacity error that is not ErrUnreachable", name, err)
	}
}

// TestFullServerIsNoGap proves that a server that refuses a new connection
// because its limit is reached answers, so the error is no gap.
func TestFullServerIsNoGap(t *testing.T) {
	t.Parallel()

	base := testURL(t)
	role, password := "odp_full_"+rand.Text(), rand.Text()
	name := pgx.Identifier{role}.Sanitize()

	admin, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	create := "CREATE ROLE " + name + " LOGIN CONNECTION LIMIT 1 PASSWORD '" + password + "'"
	if _, execErr := admin.Exec(t.Context(), create); execErr != nil {
		t.Fatalf("create the role: %v", execErr)
	}

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse the database URL: %v", err)
	}

	u.User = url.UserPassword(role, password)

	only, err := pgx.Connect(t.Context(), u.String())
	if err != nil {
		t.Fatalf("take the one connection of the role: %v", err)
	}

	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())

		if err := errors.Join(only.Close(ctx), dropRole(ctx, admin, name), admin.Close(ctx)); err != nil {
			t.Errorf("clean up: %v", err)
		}
	})

	for call, run := range slotCalls(testPool(t, u.String(), nil, withoutCheck)) {
		checkCapacity(t, call, run(t.Context()))
	}
}

// dropRole drops the role name when its sessions ended.
func dropRole(ctx context.Context, admin *pgx.Conn, name string) error {
	if _, err := admin.Exec(ctx, "DROP ROLE "+name); err != nil {
		return fmt.Errorf("drop the role: %w", err)
	}

	return nil
}

// TestWaitForAPoolSlotIsNoGap proves that the statement deadline of a call that
// got no connection from a full pool is a full pool and no gap.
func TestWaitForAPoolSlotIsNoGap(t *testing.T) {
	t.Parallel()

	pool := testPool(t, withOneConn(t, testURL(t)), nil, withCheck)

	busy, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take the one connection: %v", err)
	}

	defer busy.Release()

	for call, run := range slotCalls(pool) {
		checkCapacity(t, call, run(t.Context()))
	}
}

// testPoolIdleFor opens a pool whose connections count as idle for idle at each
// acquire, so that a test does not wait for the ping of an idle connection.
func testPoolIdleFor(t *testing.T, dbURL string, idle time.Duration) *pgxpool.Pool {
	t.Helper()

	cfg := testPool(t, dbURL, nil, withCheck).Config()
	ping := cfg.ShouldPing
	cfg.ShouldPing = func(ctx context.Context, params pgxpool.ShouldPingParams) bool {
		params.IdleDuration = idle

		return ping(ctx, params)
	}

	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("open the pool: %v", err)
	}

	t.Cleanup(pool.Close)

	return pool
}

// TestSilentConnectionOfAFullPoolIsAGap proves that a call that holds the one
// connection of its pool reports a gap when that connection goes silent: at
// the statement, and at the ping that the pool sends on an idle connection.
func TestSilentConnectionOfAFullPoolIsAGap(t *testing.T) {
	t.Parallel()

	base := testURL(t)

	for _, idle := range []time.Duration{0, idleBeforePing + 100*time.Millisecond} {
		for _, call := range []string{"transaction", "statement"} {
			t.Run(call+" after "+idle.String(), func(t *testing.T) {
				t.Parallel()

				proxy, proxied := startHoldProxy(t, base)
				pool := testPoolIdleFor(t, withOneConn(t, proxied), idle)
				warmFirstConn(t, pool)

				proxy.hold()

				if err := slotCalls(pool)[call](t.Context()); !errors.Is(err, namespace.ErrUnreachable) {
					t.Fatalf("call on a silent connection = %v, want ErrUnreachable", err)
				}
			})
		}
	}
}

// TestSweepLockCheckEndsOnASilentConnection proves that the check of the sweep
// lock has the statement deadline: a lock connection that stops answering ends
// the check with a gap, also when the caller gives no deadline.
func TestSweepLockCheckEndsOnASilentConnection(t *testing.T) {
	t.Parallel()

	proxy, proxied := startHoldProxy(t, testURL(t))

	s, err := Open(t.Context(), proxied)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}

	t.Cleanup(s.Close)

	s.reads.rt.deadline = shortDeadline

	check, release, err := s.TryLockSweep(t.Context())
	if err != nil {
		t.Fatalf("take the sweep lock: %v", err)
	}

	proxy.hold()

	bounded, cancel := context.WithTimeout(t.Context(), deadlineBound)
	defer cancel()

	if err := check(bounded); !errors.Is(err, namespace.ErrUnreachable) || bounded.Err() != nil {
		t.Errorf("check on a silent connection = %v, want ErrUnreachable before the deadline of the caller", err)
	}

	proxy.close()
	release()
}
