package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// keepWait bounds one wait for the parked restore, the blocked write, or
// their end.
const keepWait = 30 * time.Second

// keepMemSink holds the bytes of each portable file in memory, by path.
type keepMemSink struct {
	files map[string]*bytes.Buffer
}

// keepMemWriter is the writer of one file of keepMemSink.
type keepMemWriter struct {
	*bytes.Buffer
}

// Close does nothing: the buffer stays in the sink.
func (keepMemWriter) Close() error {
	return nil
}

func (s *keepMemSink) open(path string) (io.WriteCloser, error) {
	buf := &bytes.Buffer{}
	s.files[path] = buf

	return keepMemWriter{Buffer: buf}, nil
}

func (s *keepMemSink) read(path string) (io.ReadCloser, error) {
	buf, ok := s.files[path]
	if !ok {
		return nil, io.ErrUnexpectedEOF
	}

	return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
}

// openSeededKeepStore opens a fresh store with one namespace, exports it and
// stages the export back, so a keep-access apply has staged data to swap.
func openSeededKeepStore(t *testing.T) *Store {
	t.Helper()

	s, openErr := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if openErr != nil {
		t.Fatalf("open store: %v", openErr)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	seed := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           time.Now().UTC(),
		Name:                "acme",
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.CreateNamespace(t.Context(), seed); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	sink := &keepMemSink{files: map[string]*bytes.Buffer{}}

	sum, files, exportErr := s.ExportPortable(t.Context(), sink.open)
	if exportErr != nil {
		t.Fatalf("export portable: %v", exportErr)
	}

	if _, stageErr := s.StagePortable(
		t.Context(),
		sink.read,
		backup.WantOf(sum),
		files,
		storetest.StageAs(t, s),
	); stageErr != nil {
		t.Fatalf("stage portable: %v", stageErr)
	}

	return s
}

// awaitKeepSignal waits for the parked restore to reach the hook.
func awaitKeepSignal(t *testing.T, entered <-chan struct{}) {
	t.Helper()

	select {
	case <-entered:
	case <-time.After(keepWait):
		t.Fatal("keep-access restore never reached the hook")
	}
}

// awaitKeepResult waits for a parked call to end and answers its error.
func awaitKeepResult(t *testing.T, done <-chan error, what string) error {
	t.Helper()

	select {
	case err := <-done:
		return err
	case <-time.After(keepWait):
		t.Fatal(what + " never ended")

		return nil
	}
}

// TestKeepAccessHoldsWriteLockAcrossSwap proves the keep-access restore holds
// the write lock from the live read through the swap: a concurrent write
// that starts while the restore waits between them stays blocked until the
// restore ends, so a revoke between the copy and the swap cannot be lost.
// Without the lock, or with the lock taken only around the swap, the write
// lands in between and the test fails. All store calls hold the lock shared
// and only the restore holds it exclusive, so the test uses a namespace
// create as the concurrent writer.
func TestKeepAccessHoldsWriteLockAcrossSwap(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := openSeededKeepStore(t)

	entered := make(chan struct{})
	release := make(chan struct{})

	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	s.keepAccessHook = func(context.Context) {
		close(entered)
		<-release
	}

	applyDone := make(chan error, 1)

	go func() {
		_, err := s.ApplyStagingKeepingAccess(ctx)
		applyDone <- err
	}()

	awaitKeepSignal(t, entered)

	// The service, as in the server: after the restore the store refuses the
	// first version of a new namespace, and the service takes the next one.
	svc, err := namespace.NewService(namespace.Config{Store: s, Now: nil, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("new namespace service: %v", err)
	}

	writeDone := make(chan error, 1)

	go func() {
		_, createErr := svc.Create(context.WithoutCancel(ctx), "rival")
		writeDone <- createErr
	}()

	select {
	case err := <-writeDone:
		t.Fatalf("concurrent write ended during the keep: %v", err)
	case <-time.After(time.Second):
	}

	close(release)

	if err := awaitKeepResult(t, applyDone, "keep-access restore"); err != nil {
		t.Fatalf("apply keeping the access tables: %v", err)
	}

	if err := awaitKeepResult(t, writeDone, "concurrent write"); err != nil {
		t.Fatalf("concurrent write after the keep: %v", err)
	}

	if _, err := s.GetNamespace(ctx, "rival"); err != nil {
		t.Fatalf("get rival namespace after the keep: %v", err)
	}
}

// TestKeepAccessRefusesPlacementRuleOfAnotherNamespace checks that a
// keep-access restore refuses a staged placement rule that names a collection
// of another namespace. The rule is written into the staged file with the
// foreign keys off, the way a damaged or hostile backup file can hold it, so
// only the staged foreign-key check of the apply sees the row. The apply
// reports ErrRestoreAccessMismatch and the live database keeps its rules.
func TestKeepAccessRefusesPlacementRuleOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	seed := newPlacementSeed(t)
	s := seed.s

	sink := &keepMemSink{files: map[string]*bytes.Buffer{}}

	sum, files, err := s.ExportPortable(t.Context(), sink.open)
	if err != nil {
		t.Fatalf("export portable: %v", err)
	}

	_, err = s.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, storetest.StageAs(t, s))
	if err != nil {
		t.Fatalf("stage portable: %v", err)
	}

	staged := openStagedWithoutForeignKeys(t, s.stagingPath)

	_, err = staged.ExecContext(t.Context(), placementRuleInsert,
		ident.NewID("plr-"), seed.alpha.Name.String(), seed.colID, 1_700_000_000_000,
	)
	if err != nil {
		t.Fatalf("write the staged rule of alpha: %v", err)
	}

	// Close the staged file before the apply. An open handle holds a lock
	// on the file, and the apply can then fail with a busy database
	// instead of the access mismatch that this test checks. Close is safe
	// to call twice, so the cleanup of the open helper stays.
	err = staged.Close()
	if err != nil {
		t.Fatalf("close the staged file: %v", err)
	}

	_, err = s.ApplyStagingKeepingAccess(t.Context())
	if !errors.Is(err, backup.ErrRestoreAccessMismatch) {
		t.Fatalf("apply keeping the access tables = %v, want ErrRestoreAccessMismatch", err)
	}

	var rules int

	err = s.conn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM placement_rules").Scan(&rules)
	if err != nil {
		t.Fatalf("count live placement rules: %v", err)
	}

	if rules != 0 {
		t.Fatalf("live placement rules after the refused apply = %d, want 0", rules)
	}
}

// openStagedWithoutForeignKeys opens the staged file with the foreign keys
// off: the state of a damaged or hostile backup file that holds rows that no
// constraint allowed.
func openStagedWithoutForeignKeys(t *testing.T, path string) *sql.DB {
	t.Helper()

	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("resolve the staged file: %v", err)
	}

	query := url.Values{}
	query.Add("_pragma", "busy_timeout(10000)")
	query.Add("_pragma", "foreign_keys(off)")

	conn, err := sql.Open("sqlite3", (&url.URL{
		Scheme: fileScheme, Path: abs, RawQuery: query.Encode(),
	}).String())
	if err != nil {
		t.Fatalf("open the staged file: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close the staged file: %v", closeErr)
		}
	})

	return conn
}
