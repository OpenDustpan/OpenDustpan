package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func TestCheckStagedHousekeepingPrincipals(t *testing.T) {
	t.Parallel()

	const row = " WHERE id = 'prn-housekeeping-history-retention'"
	const change = "UPDATE principals SET "
	const extra = "INSERT INTO principals (id, subject, kind, source, created_at_ms, updated_at_ms) VALUES "
	for _, tc := range []struct {
		name, update string
		want         error
	}{
		{"unchanged", "", nil},
		{"disabled", change + "disabled_at_ms = 1" + row, nil},
		{"person", change + "kind = 'person'" + row, backup.ErrCorrupt},
		{"external", change + "source = 'oidc'" + row, backup.ErrCorrupt},
		{"external person", change + "kind = 'person', source = 'oidc'" + row, backup.ErrCorrupt},
		{"subject", change + "subject = 'untrusted'" + row, backup.ErrCorrupt},
		{"namespace", change + "namespace_id = (SELECT id FROM namespaces WHERE name = 'acme'), name = 'other'," +
			" subject = 'namespace-principal:' || id" + row, backup.ErrCorrupt},
		{"break glass", change + "break_glass = TRUE" + row, backup.ErrCorrupt},
		{"deleted", change + "deleted_at_ms = 1" + row, backup.ErrCorrupt},
		{"missing", "DELETE FROM principals" + row, backup.ErrCorrupt},
		{"unknown builtin", extra + "('prn-untrusted', 'other', 'service', 'builtin', 1, 1)", backup.ErrCorrupt},
		{"unknown reserved ID", extra + "('prn-housekeeping-untrusted', 'other', 'service', 'local', 1, 1)", backup.ErrCorrupt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openAt(t, membershipURL(t), "v0.4.0")
			ctx := t.Context()
			createAcme(t, s)
			if tc.update != "" {
				if _, err := s.pool.Exec(ctx, tc.update); err != nil {
					t.Fatalf("change principal: %v", err)
				}
			}
			checkHousekeepingExport(t, s, tc.want)
		})
	}
}

func checkHousekeepingExport(t *testing.T, s *Store, want error) {
	t.Helper()
	ctx := t.Context()
	files, sum, descs := storetest.PortableFiles(t, s)
	_, err := s.StagePortable(ctx, storetest.PortableOpener(files), backup.WantOf(sum), descs, storetest.StageAs(t, s))
	if want == nil {
		if err != nil {
			t.Fatalf("stage valid backup: %v", err)
		}
		if applyErr := s.ApplyStaging(ctx); applyErr != nil {
			t.Fatalf("restore valid backup: %v", applyErr)
		}
		const read = "SELECT namespace_id IS NULL FROM principals WHERE id = 'prn-housekeeping-history-retention'"
		var installation bool
		if readErr := s.pool.QueryRow(ctx, read).Scan(&installation); readErr != nil || !installation {
			t.Fatal("restored principal must have a NULL namespace ID")
		}
		return
	}
	if err == nil || !errors.Is(err, want) || strings.Contains(err.Error(), "untrusted") {
		t.Fatal("expected a corrupt backup without input in the error")
	}
}

func TestSwapRefusesChangedHousekeepingPrincipal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		keep bool
	}{{"replace access", false}, {"keep access", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openAt(t, membershipURL(t), "v0.4.0")
			ctx := t.Context()
			staged := storetest.StageRestoreArea(t, s)
			decision := backup.PlainSwap(tc.keep)

			schema, err := areaSchema(staged.Area)
			if err != nil {
				t.Fatal(err)
			}
			table := stagingTable(schema, backup.TablePrincipals)
			_, err = s.pool.Exec(
				ctx,
				"UPDATE "+table+" SET kind = 'person' WHERE id = 'prn-housekeeping-history-retention'",
			)
			if err != nil {
				t.Fatal(err)
			}

			checkHousekeepingSwap(t, s, staged, decision)
		})
	}
}

func TestCheckStagedHousekeepingReadFailure(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	err := checkStagedHousekeepingPrincipals(t.Context(), s.pool, "absent")
	if err == nil || !errors.Is(err, backup.ErrExportRead) || strings.Contains(err.Error(), "absent") {
		t.Fatal("expected a safe read failure")
	}
}

func checkHousekeepingSwap(t *testing.T, s *Store, staged storetest.StagedArea, decision backup.SwapDecision) {
	t.Helper()
	ctx := t.Context()

	// The fence must still refuse another claim before the store reads the row.
	foreign := staged.Swap
	foreign.Token++
	if _, err := s.ApplyRestoreArea(ctx, foreign, staged.Area, decision); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("foreign claim = %v, want lost claim", err)
	}

	_, swapErr := s.ApplyRestoreArea(ctx, staged.Swap, staged.Area, decision)
	if !errors.Is(swapErr, backup.ErrCorrupt) {
		t.Fatalf("swap = %v, want corrupt backup", swapErr)
	}

	op, err := s.DurableOperationsPort().Get(ctx, staged.Swap.Operation)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := op.Step(backup.RestoreStepSwap); ok {
		t.Fatal("refusal recorded a swap")
	}

	var kind string
	err = s.pool.QueryRow(ctx, "SELECT kind FROM principals WHERE id = 'prn-housekeeping-history-retention'").
		Scan(&kind)
	if err != nil || kind != "service" {
		t.Fatal("refusal changed the live principal")
	}
}

// TestSwapLocksStagedHousekeepingPrincipals holds the swap transaction after
// its checks and proves that a second connection cannot change the staged
// principals until the swap ends. The second connection uses a short lock
// timeout, so the test waits for no fixed time.
func TestSwapLocksStagedHousekeepingPrincipals(t *testing.T) {
	t.Parallel()

	url := membershipURL(t)
	s := openAt(t, url, "v0.4.0")
	staged := storetest.StageRestoreArea(t, s)
	schema, err := areaSchema(staged.Area)
	if err != nil {
		t.Fatal(err)
	}
	table := stagingTable(schema, backup.TablePrincipals)

	var updateErr error
	held := false
	s.swapHook = func(ctx context.Context) {
		held = true
		updateErr = updateStagedPrincipal(ctx, url, table)
	}

	_, applyErr := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false))
	if applyErr != nil {
		t.Fatalf("apply restore: %v", applyErr)
	}
	if !held {
		t.Fatal("swap did not run the hook")
	}
	var pgErr *pgconn.PgError
	if !errors.As(updateErr, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("update of the staged principals during the swap = %v, want a lock timeout", updateErr)
	}
}

// updateStagedPrincipal changes no value, but it needs the row lock of an
// UPDATE, which the share lock of the swap blocks.
func updateStagedPrincipal(ctx context.Context, url, table string) (err error) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(context.WithoutCancel(ctx)); closeErr != nil && err == nil {
			err = fmt.Errorf("close: %w", closeErr)
		}
	}()

	if _, err = conn.Exec(ctx, "SET lock_timeout = '200ms'"); err != nil {
		return fmt.Errorf("set lock timeout: %w", err)
	}
	_, err = conn.Exec(ctx,
		"UPDATE "+table+" SET subject = subject WHERE id = 'prn-housekeeping-history-retention'")
	if err != nil {
		return fmt.Errorf("update staged principal: %w", err)
	}
	return nil
}
