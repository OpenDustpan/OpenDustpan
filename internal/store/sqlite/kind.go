package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/installation"
)

var _ installation.KindStore = (*Store)(nil)

// ClaimKind implements installation.KindStore. It stores kind in the seeded
// row in one conditional UPDATE that changes a NULL kind only, then reads the
// stored kind. It maps any driver failure to installation.ErrUnavailable
// without driver text.
func (s *Store) ClaimKind(ctx context.Context, kind installation.Kind) (installation.Kind, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if !kind.Valid() {
		return "", fmt.Errorf("%w: %q", installation.ErrInvalidKind, kind)
	}

	_, err := s.queries.ClaimInstallationKind(ctx, sql.NullString{String: kind.String(), Valid: true})
	if err != nil {
		return "", fmt.Errorf(
			"store installation kind sqlite database: %w",
			storeerr.Sentinel(installation.ErrUnavailable, err),
		)
	}

	raw, err := s.queries.GetInstallationKind(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf(
			"select installation kind sqlite database: row is missing: %w", installation.ErrUnavailable,
		)
	}

	if err != nil {
		return "", fmt.Errorf(
			"select installation kind sqlite database: %w",
			storeerr.Sentinel(installation.ErrUnavailable, err),
		)
	}

	return installation.FromStored(raw.String)
}

// checkKind compares the kind in the database with the kind of the command
// before Open applies a migration. It does nothing without a command kind,
// and on a new database with no installation table: the baseline makes the
// table, and the claim decides. An installation table without the kind
// column fails closed with installation.ErrUnavailable: the baseline makes
// the column, so such a table is damaged, and an unknown kind is never a dev
// kind.
func (s *Store) checkKind(ctx context.Context) error {
	if s.kind == "" {
		return nil
	}

	var tables int64

	err := statementOf(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'installation'`,
	).queryRow(ctx, s.conn).
		Scan(&tables)
	if err != nil {
		return fmt.Errorf("check installation table: %w", err)
	}

	if tables == 0 {
		return nil
	}

	var columns int64

	err = statementOf(
		`SELECT COUNT(*) FROM pragma_table_info('installation') WHERE name = 'kind'`,
	).queryRow(ctx, s.conn).
		Scan(&columns)
	if err != nil {
		return fmt.Errorf("check installation columns: %w", err)
	}

	if columns == 0 {
		return fmt.Errorf("read installation kind: the installation table has no kind column: %w",
			installation.ErrUnavailable)
	}

	raw, err := s.queries.GetInstallationKind(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read installation kind: row is missing: %w", installation.ErrUnavailable)
	}

	if err != nil {
		return fmt.Errorf("read installation kind: %w", storeerr.Sentinel(installation.ErrUnavailable, err))
	}

	return installation.Check(raw.String, s.kind)
}

var _ backup.KindReader = (*Store)(nil)

// ReadKind implements backup.KindReader. It reads the stored kind and never
// claims one. It returns installation.ErrUnavailable, without driver text,
// when the row is missing, when no kind is claimed yet, when the stored value
// is not a known kind, and when the read fails.
func (s *Store) ReadKind(ctx context.Context) (installation.Kind, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.readKindLocked(ctx)
}

// readKindLocked reads the stored kind. The caller holds the store lock,
// shared or exclusive.
func (s *Store) readKindLocked(ctx context.Context) (installation.Kind, error) {
	raw, err := s.queries.GetInstallationKind(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf(
			"read installation kind sqlite database: row is missing: %w", installation.ErrUnavailable,
		)
	}

	if err != nil {
		return "", fmt.Errorf(
			"read installation kind sqlite database: %w",
			storeerr.Sentinel(installation.ErrUnavailable, err),
		)
	}

	return installation.FromStored(raw.String)
}

// StoredKind reads the installation kind of the database file at path without
// opening the store: it runs no schema check, applies no migration and claims
// no kind, so a caller can read the kind of a database whose schema differs
// from the schema of the binary. It opens an existing file read-only, under
// the guard of Open, so it fails with ErrInUse while a store holds the file.
// It answers installation.ErrUnavailable when the file has no installation
// row, no claimed kind, or a value that is not a known kind.
func StoredKind(ctx context.Context, path string) (installation.Kind, error) {
	var kind installation.Kind

	err := WithStoredKind(ctx, path, func(stored installation.Kind) error {
		kind = stored

		return nil
	})

	return kind, err
}

// WithStoredKind reads the installation kind as StoredKind does, closes the
// file, and then calls use under the guard of Open. No store can open the file
// before use returns, so use can move the file that the kind is from.
func WithStoredKind(ctx context.Context, path string, use func(installation.Kind) error) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve database path: %w", err)
	}

	resolved, err := resolveDatabasePath(abs)
	if err != nil {
		return fmt.Errorf("resolve database path: %w", err)
	}

	if _, statErr := os.Stat(resolved); statErr != nil {
		return quotedPathError("open database file", resolved, statErr)
	}

	guard, err := acquireGuard(resolved)
	if err != nil {
		return err
	}

	conn, _, err := openDatabase(ctx, resolved, url.Values{dsnModeKey: {"ro"}}, refuseWide, nil)
	if err != nil {
		return errors.Join(err, guard.release())
	}

	kind, readErr := readStoredKind(ctx, conn)

	err = errors.Join(readErr, conn.Close())
	if err == nil {
		err = use(kind)
	}

	return errors.Join(err, guard.release())
}

// readStoredKind reads the kind of the installation row on conn. A missing
// row, a NULL kind and a value that is not a known kind each fail with
// installation.ErrUnavailable, so the caller fails closed.
func readStoredKind(ctx context.Context, conn *sql.DB) (installation.Kind, error) {
	var raw sql.NullString

	err := statementOf(`SELECT kind FROM installation WHERE id = 1`).queryRow(ctx, conn).Scan(&raw)
	if err != nil {
		return "", fmt.Errorf("read installation kind: %w", storeerr.Sentinel(installation.ErrUnavailable, err))
	}

	if !raw.Valid {
		return "", fmt.Errorf("read installation kind: no command claimed the database: %w",
			installation.ErrUnavailable)
	}

	return installation.FromStored(raw.String)
}
