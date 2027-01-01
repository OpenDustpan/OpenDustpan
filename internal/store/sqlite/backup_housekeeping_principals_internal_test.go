package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"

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
			s := openWithBinary(t, "v0.4.0")
			ctx := t.Context()
			createAcme(t, s)
			if tc.update != "" {
				if _, err := s.conn.ExecContext(ctx, tc.update); err != nil {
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
		if readErr := s.conn.QueryRowContext(ctx, read).Scan(&installation); readErr != nil || !installation {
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

			s := openWithBinary(t, "v0.4.0")
			ctx := t.Context()
			staged := storetest.StageRestoreArea(t, s)
			decision := backup.PlainSwap(tc.keep)

			path, err := s.areaPath(staged.Area)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := openStagedAccess(ctx, path)
			if err != nil {
				t.Fatal(err)
			}

			_, err = conn.ExecContext(
				ctx,
				"UPDATE principals SET kind = 'person' WHERE id = 'prn-housekeeping-history-retention'",
			)
			if closeErr := conn.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			if err != nil {
				t.Fatal(err)
			}

			checkHousekeepingSwap(t, s, staged, decision)
		})
	}
}

func TestCheckStagedHousekeepingReadFailure(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := checkStagedHousekeepingPrincipals(ctx, s.conn)
	if err == nil || !errors.Is(err, backup.ErrExportRead) || strings.Contains(err.Error(), "canceled") {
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
	err = s.conn.QueryRowContext(ctx, "SELECT kind FROM principals WHERE id = 'prn-housekeeping-history-retention'").
		Scan(&kind)
	if err != nil || kind != "service" {
		t.Fatal("refusal changed the live principal")
	}
}
