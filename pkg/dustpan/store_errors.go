package dustpan

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/pgtransport"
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

	// ErrStoreFileMode reports a SQLite database file that is not a private,
	// regular file with one link. The text of the error names the file.
	ErrStoreFileMode = sqlite.ErrFileMode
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
	// ErrStoreTransportUnknown reports a PostgreSQL URL whose parsed TLS
	// configuration has a shape that is not one of the known modes.
	ErrStoreTransportUnknown = postgres.ErrTransportUnknown
	// ErrStoreTransportNotVerified reports a PostgreSQL URL with a host that
	// does not use sslmode verify-full, when the open has no
	// WithStoreInsecureTransport.
	ErrStoreTransportNotVerified = errors.New("the database connection does not verify the server")
)

// notVerifiedError names the effective mode and the host of a refused
// transport. It holds no other part of the URL.
type notVerifiedError struct {
	transport pgtransport.Transport
}

// Error answers the text of the refusal with the fix.
func (e notVerifiedError) Error() string {
	return fmt.Sprintf(
		"the database URL uses sslmode %s for host %s, which does not verify the server. "+
			"Set sslmode=verify-full in the database URL, with sslrootcert=<file> for a private CA, "+
			"or open the store with WithStoreInsecureTransport",
		e.transport.Mode, e.transport.Host,
	)
}

// Unwrap answers ErrStoreTransportNotVerified.
func (e notVerifiedError) Unwrap() error { return ErrStoreTransportNotVerified }

// checkPostgresTransport parses dsn and answers its transport. It refuses a
// fallback mode and an unknown TLS shape always, and a mode below
// verify-full unless config allows an insecure transport. It opens no
// connection.
func checkPostgresTransport(dsn string, config storeConfig) (pgtransport.Transport, error) {
	transport, err := postgres.ParseTransport(dsn)
	if err != nil {
		return pgtransport.Transport{}, fmt.Errorf("check postgres transport: %w", err)
	}

	if !transport.Verified() && !config.allowInsecureTransport {
		return pgtransport.Transport{}, fmt.Errorf(
			"check postgres transport: %w",
			notVerifiedError{transport: transport},
		)
	}

	return transport, nil
}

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

// WithStoredInstallationKind reads the installation kind that the SQLite file at
// path records, without a migration, and calls use with it. No other process can
// open the file as a store before use returns. It fails with ErrStoreInUse when
// another process holds the file, and with an error for a value that is not a
// known kind. Then it does not call use.
func WithStoredInstallationKind(ctx context.Context, path string, use func(installation.Kind) error) error {
	return sqlite.WithStoredKind(ctx, path, use)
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

// StoreContentCause answers the part of an error of OpenStore that is about the
// content of a SQLite database, for example its schema. Its text does not hold
// the path of the file. It answers nil when err has no such part: every other
// error of the open of a SQLite store can hold the path.
func StoreContentCause(err error) error {
	content, ok := errors.AsType[*sqlite.ContentError](err)
	if !ok {
		return nil
	}

	return content
}
