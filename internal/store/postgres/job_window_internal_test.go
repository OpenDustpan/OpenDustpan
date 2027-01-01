package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

// The policy writer takes no namespace fence. A second transaction must
// wait for the signature even after FreshWindow returns.
func TestDestroyWindowLocksPolicyUntilCommit(t *testing.T) {
	t.Parallel()
	s, ns := openRepeatableReadStore(t)
	ctx := t.Context()
	runner := jobRunner{s: s}
	err := runner.Write(ctx, ns.Fence(), func(tx jobstore.Tx) error {
		window, err := tx.FreshWindow(ctx)
		if err != nil {
			return fmt.Errorf("read the window: %w", err)
		}
		if window != session.DefaultFreshAuth {
			t.Errorf("window = %s, want the default", window)
		}
		during := narrowJobWindow(ctx, s)
		if pgErr, ok := errors.AsType[*pgconn.PgError](during); !ok || pgErr.Code != lockNotAvailable {
			t.Errorf("narrow during approval = %v, want SQLSTATE %s", during, lockNotAvailable)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = narrowJobWindow(ctx, s); err != nil {
		t.Fatalf("narrow after commit: %v", err)
	}
	checkNarrowedWindow(t, s, ns.Fence())
}

func checkNarrowedWindow(t *testing.T, s *Store, fence namespace.Fence) {
	t.Helper()
	ctx := t.Context()
	err := jobRunner{s: s}.Write(ctx, fence, func(tx jobstore.Tx) error {
		window, err := tx.FreshWindow(ctx)
		if err != nil {
			return fmt.Errorf("read the new window: %w", err)
		}
		if window != time.Minute {
			t.Errorf("window = %s, want one minute", window)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func narrowJobWindow(ctx context.Context, s *Store) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '200ms'"); err != nil {
			return fmt.Errorf("set lock timeout: %w", err)
		}
		if _, err := tx.Exec(ctx, "UPDATE session_policy SET token_freshness_ms = 60000 WHERE id = 1"); err != nil {
			return fmt.Errorf("narrow the window: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("write the policy: %w", err)
	}
	return nil
}

func TestDestroyWindowMissingPolicy(t *testing.T) {
	t.Parallel()
	s, ns := openRepeatableReadStore(t)
	ctx := t.Context()
	if _, err := s.pool.Exec(ctx, "DELETE FROM session_policy WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	err := jobRunner{s: s}.Write(ctx, ns.Fence(), func(tx jobstore.Tx) error {
		_, err := tx.FreshWindow(ctx)
		return err
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing policy = %v, want ErrNoRows", err)
	}
}
