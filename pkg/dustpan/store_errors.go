package dustpan

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/schema"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/installation"
)

// The errors below are the errors of the built-in stores. They are the same
// values that the store packages return, so errors.Is matches an error from
// OpenStore with them. They let a program that embeds the SDK, such as the
// binary, tell the refusals apart without importing a store package.
var (
	// ErrStoreInUse reports a SQLite file that another process holds.
	ErrStoreInUse = sqlite.ErrInUse
	// ErrStoreFailoverSetting reports a failover setting of a PostgreSQL
	// store that is not valid.
	ErrStoreFailoverSetting = postgres.ErrFailoverSetting
	// ErrStoreServerVersion reports a PostgreSQL server version that the
	// store does not support.
	ErrStoreServerVersion = postgres.ErrServerVersion
	// ErrStoreSchemaDiverged reports a database whose schema differs from the
	// schema of the binary.
	ErrStoreSchemaDiverged = schema.ErrSchemaDiverged
	// ErrStoreSchemaBeforeBaseline reports a database whose schema is older
	// than the baseline schema of the binary.
	ErrStoreSchemaBeforeBaseline = schema.ErrSchemaBeforeBaseline
	// ErrStoreMigrationsPending reports a database that has migrations to
	// apply, when the open does not migrate.
	ErrStoreMigrationsPending = schema.ErrMigrationsPending
	// ErrStoreTransportFallback reports a PostgreSQL URL whose sslmode can
	// fall back to plain text: allow, prefer, or no sslmode.
	ErrStoreTransportFallback = postgres.ErrTransportFallback
)

// CheckPostgreSQLTransport parses the PostgreSQL URL dsn and refuses it with
// ErrStoreTransportFallback when its sslmode lets a host fall back to plain
// text: allow, prefer, or no sslmode, which the driver reads as prefer. It
// opens no connection. The driver reads the files that the URL names during
// the parse. OpenStore runs the same check.
func CheckPostgreSQLTransport(dsn string) error {
	if !postgresDSNForm(dsn) {
		return errStoreDatabaseForm
	}

	if err := postgres.CheckNoFallback(dsn); err != nil {
		return fmt.Errorf("check postgres transport: %w", err)
	}

	return nil
}

// StoredInstallationKind reads the installation kind that the SQLite file at
// path records, without a migration. It fails with ErrStoreInUse when another
// process holds the file, and with an error for a value that is not a known
// kind.
func StoredInstallationKind(ctx context.Context, path string) (installation.Kind, error) {
	return sqlite.StoredKind(ctx, path)
}

// IsDevBuildVersion reports whether version names a dev build. A dev build
// counts as newer than every release.
func IsDevBuildVersion(version string) bool {
	return schema.IsDevBuild(version)
}

// HighestMinimumBinaryVersion returns the highest of the minimum binary
// versions that values hold, or an empty string when values has none.
func HighestMinimumBinaryVersion(values []string) (string, error) {
	return schema.HighestMinimum(values)
}
