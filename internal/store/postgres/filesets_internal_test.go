package postgres

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/filesets"
	"opendustpan.org/opendustpan/internal/filesets/filesetstest"
	"opendustpan.org/opendustpan/internal/store/filesetstore"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func seedFileSet(t *testing.T) (*Store, filesets.Record) {
	t.Helper()

	s := openForSavedViews(t)

	return s, filesetstest.Seed(t, filesetstest.Fixture{Backend: s, Store: s.FileSets()})
}

// Layer: the checks of the schema. Each statement goes straight to the
// database.
func TestFileSetSchemaRefuses(t *testing.T) {
	t.Parallel()

	s, _ := seedFileSet(t)

	for name, statement := range filesetstest.SchemaViolations() {
		if _, err := s.pool.Exec(t.Context(), statement); !isCheckViolation(err) {
			t.Errorf("%s = %v, want a check violation", name, err)
		}
	}
}

// Layers: the check of a staged backup and the decode of a row at a read. Each
// row goes straight to its layer, as if the database accepted it from a damaged
// backup.
func TestFileSetHostileRowsAreRefused(t *testing.T) {
	t.Parallel()

	good, _ := seedFileSet(t)
	if err := checkStagedFileSets(t.Context(), good.pool, currentSchema(t, good)); err != nil {
		t.Fatalf("check of a good row: %v", err)
	}

	for name, statement := range filesetstest.HostileRows() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s, _ := seedFileSet(t)
			if _, err := s.pool.Exec(t.Context(), statement); err != nil {
				t.Fatalf("change the row: %v", err)
			}

			staging := currentSchema(t, s)
			if err := checkStagedFileSets(t.Context(), s.pool, staging); !errors.Is(err, backup.ErrCorrupt) {
				t.Errorf("staged check = %v, want ErrCorrupt", err)
			}

			// The restore reads the rows through this check.
			if err := checkStagedOwnedRows(t.Context(), s.pool, staging); !errors.Is(err, backup.ErrCorrupt) {
				t.Errorf("staged check of all owned rows = %v, want ErrCorrupt", err)
			}
		})
	}
}

func TestFileSetReadRefusesAHostileRow(t *testing.T) {
	t.Parallel()

	s, rec := seedFileSet(t)

	const statement = `UPDATE file_sets SET tar_blob = 'tar-../x'`

	if _, err := s.pool.Exec(t.Context(), statement); err != nil {
		t.Fatalf("change the row: %v", err)
	}

	if _, err := s.FileSets().Get(t.Context(), rec.Ref); !errors.Is(err, filesetstore.ErrCorrupt) {
		t.Errorf("read = %v, want ErrCorrupt", err)
	}
}

func TestStagedFileSetWithNoNamespaceIsRefused(t *testing.T) {
	t.Parallel()

	s, _ := seedFileSet(t)

	for _, statement := range []string{
		`ALTER TABLE file_sets DROP CONSTRAINT file_sets_namespace_id_fkey`,
		`UPDATE file_sets SET namespace_id = 'ns-gone'`,
	} {
		if _, err := s.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("change the row: %v", err)
		}
	}

	if err := checkStagedFileSets(t.Context(), s.pool, currentSchema(t, s)); !errors.Is(err, backup.ErrCorrupt) {
		t.Errorf("staged check = %v, want ErrCorrupt", err)
	}
}

// loseUpdates makes each update of a file set change no row.
func loseUpdates(t *testing.T, s *Store) {
	t.Helper()

	for _, statement := range []string{
		`CREATE FUNCTION lose_commit() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END'`,
		`CREATE TRIGGER lose_commit BEFORE UPDATE ON file_sets FOR EACH ROW EXECUTE FUNCTION lose_commit()`,
	} {
		if _, err := s.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make the trigger: %v", err)
		}
	}
}

// Layer: the count of the changed rows in a redaction. Without its mark, a
// redaction must not be stored.
func TestFileSetRedactionThatChangesNoRowFails(t *testing.T) {
	t.Parallel()

	s, rec := seedFileSet(t)
	r, e := filesetstest.SeedRedaction(t, rec)

	loseUpdates(t, s)

	fence := namespace.Fence{Namespace: rec.Ref.Unit.Namespace, FailoverVersion: 1}

	_, err := s.FileSets().RedactItem(t.Context(), r, nil, e, fence)
	if !errors.Is(err, filesetstore.ErrCorrupt) {
		t.Errorf("redaction that changes no row = %v, want ErrCorrupt", err)
	}
}

// Layer: the count of the changed rows in a commit. The trigger makes the
// update change no row, as a lost lock would. The commit must not answer that
// the record names the tar file.
func TestFileSetCommitThatChangesNoRowFails(t *testing.T) {
	t.Parallel()

	s, rec := seedFileSet(t)

	statement := `UPDATE file_sets SET tar_blob = '', stored_size = 0, stored_md5 = ''`
	if _, err := s.pool.Exec(t.Context(), statement); err != nil {
		t.Fatalf("remove the tar file: %v", err)
	}

	loseUpdates(t, s)

	fence := namespace.Fence{Namespace: rec.Ref.Unit.Namespace, FailoverVersion: 1}

	_, err := s.FileSets().Commit(t.Context(), rec.Ref, rec.Stored, fence)
	if !errors.Is(err, filesetstore.ErrCorrupt) {
		t.Errorf("commit that changes no row = %v, want ErrCorrupt", err)
	}
}

// Layer: the insert count guards the key in the same transaction.
func TestFileSetReserveRollsBackItsKey(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	for _, statement := range []string{
		`CREATE FUNCTION lose_insert() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END'`,
		`CREATE TRIGGER lose_insert BEFORE INSERT ON file_sets FOR EACH ROW EXECUTE FUNCTION lose_insert()`,
	} {
		if _, err := s.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make the trigger: %v", err)
		}
	}

	filesetstest.CheckReserveRollback(t, filesetstest.Fixture{Backend: s, Store: s.FileSets()}, filesetstore.ErrCorrupt)
}

func TestFileSetLostRedactionMark(t *testing.T) {
	t.Parallel()
	s := openForSavedViews(t)
	filesetstest.CheckLostRedactionMark(t, filesetstest.Fixture{Backend: s, Store: s.FileSets()}, func() {
		if _, err := s.pool.Exec(t.Context(), "UPDATE file_sets SET redacted_at_ms = 0"); err != nil {
			t.Fatal(err)
		}
	})
}
