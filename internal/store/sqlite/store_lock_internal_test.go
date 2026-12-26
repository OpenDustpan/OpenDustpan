package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// errLockProbe is what lockedConnector answers to each connect.
var errLockProbe = errors.New("the lock probe gives no connection")

// lockedConnector is a connector that counts the connects while nobody holds mu.
type lockedConnector struct {
	mu       *sync.RWMutex
	calls    *atomic.Int64
	unlocked *atomic.Int64
}

func (p lockedConnector) Connect(context.Context) (driver.Conn, error) {
	p.calls.Add(1)

	if p.mu.TryLock() {
		p.mu.Unlock()
		p.unlocked.Add(1)
	}

	return nil, errLockProbe
}

func (lockedConnector) Driver() driver.Driver { return fakeReadDriver{} }

// storeCall calls one method of a store.
type storeCall func(ctx context.Context, s *Store) error

// auditCalls returns the calls of the audit log.
func auditCalls() map[string]storeCall {
	e := activeMemberEntry()
	fence := namespace.Fence{Namespace: audit.ServerScope, FailoverVersion: 0}
	named := e
	named.Namespace = "acme"
	inNamespace := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	page := audit.Page{Before: 0, Size: 1}
	differs := func(audit.Entry, bool) bool { return true }

	return map[string]storeCall{
		"Append": func(ctx context.Context, s *Store) error {
			_, err := s.Append(ctx, inNamespace, named)

			return err
		},
		"AppendAll": func(ctx context.Context, s *Store) error {
			_, err := s.AppendAll(ctx, inNamespace, []audit.Entry{named})

			return err
		},
		"AppendIfNewestDiffers": func(ctx context.Context, s *Store) error {
			_, _, err := s.AppendIfNewestDiffers(ctx, inNamespace, named, differs)

			return err
		},
		"AppendServer": func(ctx context.Context, s *Store) error {
			_, err := s.AppendServer(ctx, e)

			return err
		},
		"AppendServerAll": func(ctx context.Context, s *Store) error {
			_, err := s.AppendServerAll(ctx, []audit.Entry{e})

			return err
		},
		"List": func(ctx context.Context, s *Store) error {
			_, err := s.List(ctx, "acme", page)

			return err
		},
		"ListObject": func(ctx context.Context, s *Store) error {
			_, err := s.ListObject(ctx, "acme", "prn-1", page)

			return err
		},
		"StartChain": func(ctx context.Context, s *Store) error {
			_, err := s.StartChain(ctx, fence, e)

			return err
		},
		"EndChain": func(ctx context.Context, s *Store) error {
			_, err := s.EndChain(ctx, fence, e)

			return err
		},
		"SwapChainRecord": func(ctx context.Context, s *Store) error {
			var rec audit.ChainRecord

			return s.SwapChainRecord(ctx, rec, rec)
		},
		"ApproveChainChange": func(ctx context.Context, s *Store) error {
			var (
				start   durable.StartRequest
				started audit.ChainChange
			)

			start.Key, start.Kind, start.Version, start.Input = "one", "audit.chain", 1, []byte("{}")
			_, err := s.ApproveChainChange(ctx, e, started, start, "two")

			return err
		},
	}
}

// otherCalls returns the calls of the other areas.
func otherCalls() map[string]storeCall {
	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}

	return map[string]storeCall{
		"After": func(ctx context.Context, s *Store) error {
			_, err := s.After(ctx, "acme", 0, 1)

			return err
		},
		"SinkCursor": func(ctx context.Context, s *Store) error {
			_, err := s.SinkCursor(ctx, "sink", "acme")

			return err
		},
		"AdvanceSinkCursor": func(ctx context.Context, s *Store) error {
			claim := durable.Claim{Operation: "op-1", Owner: "one", Token: 1, ExpiresAt: time.Time{}}

			return s.AdvanceSinkCursor(ctx, fence, claim, "sink", 1)
		},
		"AppliedMigrations": func(ctx context.Context, s *Store) error {
			_, err := s.AppliedMigrations(ctx)

			return err
		},
		"ArtifactSweepCursor": func(ctx context.Context, s *Store) error {
			_, err := s.ArtifactSweepCursor(ctx)

			return err
		},
		"SetArtifactSweepCursor": func(ctx context.Context, s *Store) error {
			return s.SetArtifactSweepCursor(ctx, "")
		},
		"the check before the copy of a swap": func(ctx context.Context, s *Store) error {
			var (
				f    durable.StepFence
				area backup.StagingArea
			)

			return s.checkSwapStart(ctx, f, area, "")
		},
		"CreateAgentHMACKey": func(ctx context.Context, s *Store) error {
			return s.CreateAgentHMACKey(ctx, []byte("sealed"), time.UnixMilli(1))
		},
		"DiscardStateVersion": func(ctx context.Context, s *Store) error {
			return s.DiscardStateVersion(ctx, "sv-1", fence)
		},
		"GetChangeOrder": func(ctx context.Context, s *Store) error {
			_, err := s.GetChangeOrder(ctx, "cho-1")

			return err
		},
		"ListChangeOrders": func(ctx context.Context, s *Store) error {
			var q changeorder.Filter

			q.Namespace = "acme"
			_, err := s.ListChangeOrders(ctx, q)

			return err
		},
	}
}

// TestCallsHoldTheStoreLock proves that each call holds the lock of the store
// while it uses the database. Close and the swap of a restore take the lock
// alone, so a call without it can write into files that they closed or
// replaced.
func TestCallsHoldTheStoreLock(t *testing.T) {
	t.Parallel()

	calls := auditCalls()
	maps.Copy(calls, otherCalls())

	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newStore(nil, "", nil)
			probe := lockedConnector{mu: &s.mu, calls: &atomic.Int64{}, unlocked: &atomic.Int64{}}
			s.conn = sql.OpenDB(probe)
			s.queries = db.New(s.conn)

			t.Cleanup(func() {
				if err := s.conn.Close(); err != nil {
					t.Errorf("close: %v", err)
				}
			})

			if err := call(t.Context(), s); err == nil {
				t.Error("the call passed with no connection")
			}

			if probe.calls.Load() == 0 {
				t.Fatal("the call did not ask for a connection: the test proves nothing")
			}

			if n := probe.unlocked.Load(); n != 0 {
				t.Errorf("%d connects without the lock of the store", n)
			}
		})
	}
}

// TestFirstPassOfARestoreHoldsTheStoreLock proves that the first pass of a
// swap, which opens the live database through its path, holds the lock of the
// store, so Close waits for it.
func TestFirstPassOfARestoreHoldsTheStoreLock(t *testing.T) {
	t.Parallel()

	s := openSwapStore(t)
	staged := storetest.StageRestoreArea(t, s)

	var ran, free bool

	s.swapInFirstPassHook = func(context.Context) {
		ran, free = true, s.mu.TryLock()
		if free {
			s.mu.Unlock()
		}
	}

	if _, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false)); err != nil {
		t.Fatalf("apply the staged area: %v", err)
	}

	if !ran || free {
		t.Errorf("first pass ran = %t, lock free = %t, want true and false", ran, free)
	}
}
