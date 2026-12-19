package cli

import (
	"errors"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/internal/store/pgtransport"
)

// AllowInsecureDatabaseFlag is the name of the flag that lets serve and the
// host command open a PostgreSQL store with a transport that does not verify
// the server.
const AllowInsecureDatabaseFlag = "allow-insecure-database"

// allowInsecureDatabaseEnv is the variable of AllowInsecureDatabaseFlag.
const allowInsecureDatabaseEnv = "DUSTPAN_ALLOW_INSECURE_DATABASE"

// ErrDatabaseTransport reports a PostgreSQL database URL whose transport the
// start refuses: a mode below verify-full without --allow-insecure-database,
// a mode that can fall back to plain text, or a TLS configuration of an
// unknown shape.
var ErrDatabaseTransport = errors.New("the database transport is refused")

// databaseTransportError is the text of a refusal. It wraps
// ErrDatabaseTransport and the error of the classifier, when one exists.
type databaseTransportError struct {
	text  string
	cause error
}

// Error answers the text of the refusal.
func (e *databaseTransportError) Error() string { return e.text }

// Unwrap answers ErrDatabaseTransport and the cause.
func (e *databaseTransportError) Unwrap() []error {
	if e.cause == nil {
		return []error{ErrDatabaseTransport}
	}

	return []error{ErrDatabaseTransport, e.cause}
}

// verifyFullFix is the fix that each refusal names.
const verifyFullFix = "Set sslmode=verify-full in the database URL, with sslrootcert=<file> for a private CA."

// DatabaseSettings holds the settings that decide whether serve may open its
// database with the transport of the URL.
type DatabaseSettings struct {
	// URL is the value of --database.
	URL string
	// AllowInsecure is the value of --allow-insecure-database.
	AllowInsecure bool
}

// DatabaseTransport parses a PostgreSQL --database URL and applies the rule
// of CheckDatabaseTransport. It answers the transport, so that the caller can
// log the warning of an allowed weaker mode. A value that is not a
// PostgreSQL URL answers the zero transport and no error: the form checks of
// the caller and of the store refuse it. It opens no connection. pgx reads
// the files that the URL names (sslrootcert, sslcert, sslkey) and the PG*
// variables during the parse.
func DatabaseTransport(s DatabaseSettings) (pgtransport.Transport, error) {
	none := pgtransport.Transport{Mode: "", Host: ""}

	if !IsPostgresURL(s.URL) {
		return none, nil
	}

	transport, err := pgtransport.Parse(s.URL)
	if err != nil {
		return none, parseRefusal(err)
	}

	if checkErr := CheckDatabaseTransport(s, transport); checkErr != nil {
		return none, checkErr
	}

	return transport, nil
}

// IsPostgresURL reports whether database names a PostgreSQL store.
func IsPostgresURL(database string) bool {
	return strings.HasPrefix(database, "postgres://") || strings.HasPrefix(database, "postgresql://")
}

// parseRefusal answers the refusal of a URL that the classifier refused.
func parseRefusal(err error) error {
	if fallback, ok := errors.AsType[*pgtransport.FallbackError](err); ok {
		return &databaseTransportError{
			text: fmt.Sprintf(
				"the database URL uses sslmode %s for host %s, which can fall back to plain text. %s "+
					"To accept a connection without verified TLS, set sslmode=disable, require or verify-ca, "+
					"and --%s (%s).",
				fallback.Mode, fallback.Host, verifyFullFix, AllowInsecureDatabaseFlag, allowInsecureDatabaseEnv,
			),
			cause: err,
		}
	}

	if errors.Is(err, pgtransport.ErrUnknown) {
		return &databaseTransportError{
			text: fmt.Sprintf(
				"the database URL has a TLS configuration of an unknown form (%v). %s",
				err,
				verifyFullFix,
			),
			cause: err,
		}
	}

	return fmt.Errorf("check --database: %w", err)
}

// CheckDatabaseTransport applies the transport rule of the start to t:
// verify-full passes; a weaker mode passes only with s.AllowInsecure. The
// caller logs a warning when a weaker mode passes. An unknown mode fails
// closed, also with s.AllowInsecure. It does not read s.URL.
func CheckDatabaseTransport(s DatabaseSettings, t pgtransport.Transport) error {
	switch t.Mode {
	case pgtransport.ModeVerifyFull:
		return nil
	case pgtransport.ModeVerifyCA, pgtransport.ModeRequire, pgtransport.ModeDisable, pgtransport.ModeUnixSocket:
		if s.AllowInsecure {
			return nil
		}

		return &databaseTransportError{
			text: fmt.Sprintf(
				"the database URL uses sslmode %s for host %s, which does not verify the server. %s "+
					"To accept a connection without verified TLS, set --%s (%s).",
				t.Mode, t.Host, verifyFullFix, AllowInsecureDatabaseFlag, allowInsecureDatabaseEnv,
			),
			cause: nil,
		}
	}

	return &databaseTransportError{
		text:  fmt.Sprintf("the database URL has a transport of an unknown mode %q. %s", string(t.Mode), verifyFullFix),
		cause: pgtransport.ErrUnknown,
	}
}

// DatabaseTransportWarning is the message of the warning that serve logs at
// each start with --allow-insecure-database and a mode below verify-full.
const DatabaseTransportWarning = "the database connection has no verified TLS"
