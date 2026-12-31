package backup_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/secret"
)

// longWrapperIDs returns n different IDs of the largest length.
func longWrapperIDs(n int) []string {
	ids := make([]string, 0, n)

	for i := range n {
		ids = append(ids, fmt.Sprintf("%0*d", secret.MaxWrapperIDBytes, i))
	}

	return ids
}

// hostileWrapperIDs returns the lists of key IDs that each reader and the writer
// of a backup must refuse.
func hostileWrapperIDs() map[string][]string {
	return map[string][]string{
		"an ID of 8 MiB":  {"kek-1", strings.Repeat("\x01", 8<<20)},
		"an ID too long":  {"kek-1", strings.Repeat("k", secret.MaxWrapperIDBytes+1)},
		"an empty ID":     {"kek-1", ""},
		"a control":       {"kek-1", "kek\r\n2"},
		"a repeated ID":   {"kek-1", "kek-2", "kek-1"},
		"too many IDs":    longWrapperIDs(backup.MaxWrapperIDs + 1),
		"200000 long IDs": longWrapperIDs(200_000),
	}
}

// requireShortCorrupt proves that err is ErrCorrupt with a text that does not
// grow with the hostile list.
func requireShortCorrupt(t *testing.T, err error) {
	t.Helper()

	if err == nil || !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("err = %.300v, want ErrCorrupt", err)
	}

	if n := len(err.Error()); n > 2048 {
		t.Fatalf("the error has %d bytes, want 2048 at most", n)
	}
}

// TestReadersRefuseHostileWrapperIDs proves that a manifest with a hostile list
// is refused where it is read, before a stage.
func TestReadersRefuseHostileWrapperIDs(t *testing.T) {
	t.Parallel()

	for name, ids := range hostileWrapperIDs() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newCheckSetup(t)
			s.manifest.WrapperIDs = ids
			s.rewriteCheckManifest(t)

			_, _, err := s.check(t, testWrapper(), "")
			requireShortCorrupt(t, err)
			s.assertNoStage(t)
		})
	}
}

// TestCheckRestoreRefusesHostileStagedWrapperIDs proves the same for the IDs of
// the staged records, with a manifest that is good.
func TestCheckRestoreRefusesHostileStagedWrapperIDs(t *testing.T) {
	t.Parallel()

	for name, ids := range hostileWrapperIDs() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newCheckSetup(t)
			s.live.staged.WrapperIDs = ids

			_, _, err := s.check(t, testWrapper(), "")
			requireShortCorrupt(t, err)
			s.assertTargetIntact(t)
		})
	}
}

// TestBackupRefusesWrapperIDsThatNoRestoreAccepts proves that a backup with
// such a list stops before the first copy and the manifest.
func TestBackupRefusesWrapperIDsThatNoRestoreAccepts(t *testing.T) {
	t.Parallel()

	for name, ids := range hostileWrapperIDs() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			const key = "namespaces/ns-aaaaaaaaaaaaaaaaaaaa/tofu/ws1/sv1/a1"

			data := []byte("state")
			sum := testSummary(blobRef(key, data))
			sum.WrapperIDs = ids
			fix := newFixture(t, &stubExporter{sum: sum, data: []byte("sql-bytes"), err: nil}, 0)
			seedSource(t, fix.source, map[string][]byte{key: data})

			if _, err := fix.service.Run(t.Context(), "bkp-ids"); !errors.Is(err, backup.ErrFailed) {
				t.Fatalf("run = %.300v, want ErrFailed", err)
			}

			if fix.target.has("blobs/"+key) || fix.target.has(manifestKeyOf("bkp-ids")) {
				t.Fatal("the target holds a blob or a manifest of the refused backup")
			}
		})
	}
}

// TestBackupWithTheMostWrapperIDsIsRead proves that the writer makes no manifest
// that the reader refuses: the largest list that a backup accepts reads back
// the same.
func TestBackupWithTheMostWrapperIDsIsRead(t *testing.T) {
	t.Parallel()

	sum := testSummary()
	sum.WrapperIDs = longWrapperIDs(backup.MaxWrapperIDs)
	fix := newFixture(t, &stubExporter{sum: sum, data: []byte("{}"), err: nil}, 0)

	if _, err := fix.service.Run(t.Context(), "bkp-most"); err != nil {
		t.Fatalf("run: %v", err)
	}

	manifest, err := fix.service.ReadManifest(t.Context(), "bkp-most")
	if err != nil || !slices.Equal(manifest.WrapperIDs, sum.WrapperIDs) {
		t.Fatalf("read manifest: %d IDs, %v, want the %d IDs of the backup",
			len(manifest.WrapperIDs), err, len(sum.WrapperIDs))
	}
}

// TestRestoreRefusesHostileStagedWrapperIDs proves that the stage step of a
// restore refuses the IDs before it stores them in its result.
func TestRestoreRefusesHostileStagedWrapperIDs(t *testing.T) {
	t.Parallel()

	setup := newRestoreServiceSetup(t)
	setup.live.checks.staged.WrapperIDs = []string{"kek-1", strings.Repeat("\x01", 8<<20)}

	id, err := startRestoreOf(t, setup, plainRestore())
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	row := waitRestoreEnd(t, setup.regs, id)
	if row.State != backup.RestoreFailed || len(row.Error) > 2048 {
		t.Fatalf("restore = %q with an error of %d bytes, want failed with a short text", row.State, len(row.Error))
	}

	op, err := setup.live.ops.Get(t.Context(), operationIDOf(t.Context(), t, setup, id))
	if err != nil {
		t.Fatalf("get the operation: %v", err)
	}

	for _, step := range op.Steps {
		if step.Name == backup.RestoreStepStage {
			t.Fatalf("the stage step stored a result of %d bytes, want none", len(step.Result))
		}
	}
}
