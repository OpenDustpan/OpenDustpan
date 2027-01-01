package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest/requesttest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/selfservicestore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func newSelfServiceGuardHarness(t *testing.T) requesttest.Harness {
	t.Helper()

	return selfServiceGuardHarness(t, openForSavedViews(t))
}

func selfServiceGuardHarness(t *testing.T, s *Store) requesttest.Harness {
	t.Helper()

	ours := ensureInternalNamespace(t, s, requesttest.Ours)
	theirs := ensureInternalNamespace(t, s, requesttest.Theirs)

	requesttest.Publish(t, s.SelfServiceBlueprints(), ours)
	requesttest.Publish(t, s.SelfServiceBlueprints(), theirs)

	schema := currentSchema(t, s)

	return requesttest.Harness{
		Requests: func(units selfservice.UnitTx) selfservice.Store {
			if units == nil {
				return s.SelfServiceRequests(nil)
			}

			return s.SelfServiceRequests(func(pgx.Tx) selfservice.UnitTx { return units })
		},
		Quota:  s.QuotaCounter(),
		Starts: s.DurableOperations().SubscribeStarts,
		Apply: func(ctx context.Context, statement string) error {
			_, err := s.pool.Exec(ctx, statement)
			if err != nil {
				return fmt.Errorf("apply the statement: %w", err)
			}

			return nil
		},
		Corrupt: selfservicestore.ErrCorruptRequest,
		CheckStaged: func(ctx context.Context) error {
			return checkStagedSelfServiceRequests(ctx, s.pool, schema)
		},
		Count: func(ctx context.Context, table string) (int, error) {
			var n int

			err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n)
			if err != nil {
				return 0, fmt.Errorf("count rows: %w", err)
			}

			return n, nil
		},
		StateWrite: func(ctx context.Context, fence namespace.Fence, w *selfservice.StateWrite) (bool, error) {
			return selfServiceStateWrite(ctx, s, fence, w)
		},
		Entries: func(ctx context.Context, ns namespace.Name) ([]audit.Entry, error) {
			listing, err := s.List(ctx, ns, audit.Page{Size: audit.MaxPageSize, Before: 0})
			slices.Reverse(listing.Entries)

			return listing.Entries, err
		},
		Unit:       selfServiceTestUnit(t, s, ours, requesttest.UnitName),
		OtherUnit:  selfServiceTestUnit(t, s, ours, requesttest.OtherUnitName),
		TheirUnit:  selfServiceTestUnit(t, s, theirs, requesttest.UnitName),
		Fence:      ours,
		TheirFence: theirs,
	}
}

// selfServiceStateWrite publishes the final state version of w as the store of a
// tool does, and gives w to the state marker in the same transaction.
func selfServiceStateWrite(
	ctx context.Context, s *Store, fence namespace.Fence, w *selfservice.StateWrite,
) (bool, error) {
	applied := false

	err := selfServiceRunner{s: s, units: nil}.Write(ctx, fence, func(tx selfservicestore.RequestTx) error {
		own, ok := tx.(*selfServiceTx)
		if !ok {
			return fmt.Errorf("%w: transaction %T", errors.ErrUnsupported, tx)
		}

		// The unit can be in another namespace than the fence. The publication locks the
		// namespace of the unit itself, so such a write gets as far as the marker, and
		// the test reaches the check of the marker. Only a transaction with the lock of
		// @server can lock two namespaces, so the test says that it holds that lock.
		open := auditlock.NewOpen(own.q).WithServerLock()

		locked, err := auditlock.Existing(ctx, open, w.Unit.Namespace())
		if err != nil {
			return err
		}

		err = publishUnitState(ctx, own.q, unitStateWrite{
			locked: locked, kind: unitStateWriteState, nsName: w.Unit.Namespace().String(), unitID: w.Unit.UnitID(),
			version: "sv-1", final: true, origin: identity.StateOrigin{Job: string(w.Job), Commit: ""}, atMs: 1,
			exec: nil, schema: "", logger: nil,
		})
		if err != nil {
			return err
		}

		marker, err := selfServiceMarker(own.locked, fence)
		if err != nil {
			return err
		}

		applied, err = marker.MarkApplied(ctx, w)

		return err
	})

	return applied, err
}

// selfServiceTestUnit makes the workspace name in the namespace of fence.
func selfServiceTestUnit(t *testing.T, s *Store, fence namespace.Fence, name string) identity.Object {
	t.Helper()

	now := time.UnixMilli(1_700_000_000_000).UTC()
	w := workspace.Workspace{
		NamespaceID: "", CreatedAt: now, UpdatedAt: now,
		Lock:         workspace.Lock{LockedAt: time.Time{}, ID: "", Holder: "", Reason: "", TokenID: "", JobID: ""},
		LastRelease:  workspace.NoRelease(),
		ID:           workspace.ID(ident.NewID("ws-")),
		Revision:     1,
		Ref:          workspace.Ref{Namespace: fence.Namespace, Name: workspace.Name(name)},
		Overrides:    namespace.Overrides{Forced: false, Unlocked: false},
		Origin:       identity.StateOrigin{Job: "", Commit: ""},
		InCollection: false,
	}

	if err := s.CreateWorkspace(t.Context(), w, fence); err != nil {
		t.Fatalf("create workspace: %v", err)
	}

	u, err := identity.UnitObject("opentofu", fence.Namespace, name)
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	return u.WithUnitID(string(w.ID))
}

func TestSelfServiceRequestsGuards(t *testing.T) {
	t.Parallel()

	requesttest.Run(t, newSelfServiceGuardHarness)
}

// TestCheckStagedSelfServiceRequestsRefusesMissingParents proves that a request with
// no namespace and a revision with no request are corrupt. An inner join would
// skip such a row, and the restore would bring it in.
func TestCheckStagedSelfServiceRequestsRefusesMissingParents(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, update string }{
		{"a request with no namespace", `UPDATE self_service_requests SET namespace_id = 'ns-gone'`},
		{"a revision with no request", `DELETE FROM self_service_requests`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			fence := ensureInternalNamespace(t, s, requesttest.Ours)
			requesttest.Publish(t, s.SelfServiceBlueprints(), fence)
			requesttest.Seed(t, s.SelfServiceRequests(nil), fence)

			// The foreign keys refuse this change, so the test drops the keys in
			// its own schema first.
			for _, stmt := range []string{
				`ALTER TABLE self_service_requests DROP CONSTRAINT self_service_requests_namespace_id_fkey`,
				`ALTER TABLE self_service_revisions DROP CONSTRAINT self_service_revisions_request_id_fkey`,
				tc.update,
			} {
				if _, execErr := s.pool.Exec(t.Context(), stmt); execErr != nil {
					t.Fatalf("%s: %v", stmt, execErr)
				}
			}

			err := checkStagedSelfServiceRequests(t.Context(), s.pool, currentSchema(t, s))
			if !errors.Is(
				err,
				backup.ErrCorrupt,
			) {
				t.Fatalf("check = %v, want backup.ErrCorrupt", err)
			}
		})
	}
}

// TestSelfServiceRequestsUpdatesGuardTheirRow proves that each update alone refuses a
// stale version, another namespace and an ended revision. The shared code
// checks the same facts before it writes.
func TestSelfServiceRequestsUpdatesGuardTheirRow(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	h := selfServiceGuardHarness(t, s)
	fence := h.Fence
	req := requesttest.Seed(t, h.Requests(nil), fence)

	err := s.runTxHandle(t.Context(), func(tx pgx.Tx, q *db.Queries) error {
		w := selfServiceTx{tx: tx, q: q, units: nil, locked: auditlock.Tx{}, fence: fence, starts: nil}

		row, _, readErr := w.Request(t.Context(), req.Ref)
		if readErr != nil {
			return readErr
		}

		// UpdateRequest writes at the version before the one of the row.
		wantUpdated(
			t,
			"UpdateRequest(stale version)",
			"false",
			func() (bool, error) { return w.UpdateRequest(t.Context(), &row) },
		)

		row.Version++
		row.Namespace = requesttest.Theirs.String()

		wantUpdated(
			t,
			"UpdateRequest(another namespace)",
			"false",
			func() (bool, error) { return w.UpdateRequest(t.Context(), &row) },
		)

		rev, _, readErr := w.Revision(t.Context(), row.ID, 1)
		if readErr != nil {
			return readErr
		}

		rev.State = string(selfservice.StateFailed)

		wantUpdated(
			t,
			"UpdateRevision(in flight)",
			"true",
			func() (bool, error) { return w.UpdateRevision(t.Context(), &rev) },
		)

		wantUpdated(
			t,
			"UpdateRevision(ended)",
			"false",
			func() (bool, error) { return w.UpdateRevision(t.Context(), &rev) },
		)

		return nil
	}, nil)
	if err != nil {
		t.Fatalf("update the rows: %v", err)
	}
}

// wantUpdated runs update and checks whether it found its row: want is "true" or "false".
func wantUpdated(t *testing.T, what, want string, update func() (bool, error)) {
	t.Helper()

	ok, err := update()
	if err != nil || strconv.FormatBool(ok) != want {
		t.Errorf("%s = %v, %v, want %s", what, ok, err, want)
	}
}
