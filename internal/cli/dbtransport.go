package cli

import (
	"errors"
	"strings"

	"opendustpan.org/opendustpan/internal/store/pgtransport"
)

// databaseFlag is the name of the flag of the database URL.
const databaseFlag = "database"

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

// The parts of the reasons below.
const (
	// verifyFullFix is the fix that each refusal names.
	verifyFullFix = "Set sslmode=verify-full in the database URL, with sslrootcert=<file> for a private CA."

	acceptFallback = ", which can fall back to plain text. " + verifyFullFix +
		" To accept a connection without verified TLS, set sslmode=disable, require or verify-ca, and --" +
		AllowInsecureDatabaseFlag + " (" + allowInsecureDatabaseEnv + ")."
	acceptInsecure = ", which does not verify the server. " + verifyFullFix +
		" To accept a connection without verified TLS, set --" + AllowInsecureDatabaseFlag +
		" (" + allowInsecureDatabaseEnv + ")."
)

// The reasons for a PostgreSQL URL that a command refuses.
const (
	// ErrDatabaseUnclear is a URL whose user part, host or port is not clear.
	ErrDatabaseUnclear = ReasonError(
		"the user part, the host or the port of the URL is not clear: encode @ as %40 in the " +
			"password, and encode each other character that is not a letter or a digit in it too, for example / as %2F",
	)

	// ErrDatabaseQuery is a URL whose query is not clear.
	ErrDatabaseQuery = ReasonError(
		"a setting after the ? of the URL is not clear: write ?<name>=<value>&<name>=<value>, " +
			"remove a space at the end, and write # as %23, ; as %3B, % as %25 and a space as %20",
	)

	// ErrDatabaseSettingPlace is a URL with a setting before the ?.
	ErrDatabaseSettingPlace = ReasonError(
		"the URL has a &, a ; or a = in the user name, in the host or in the name of the database: " +
			"write a login as <user>:<password>@ before the host, and " +
			"write ? before the first setting. In the user name and in the name of the database, " +
			"write & as %26, ; as %3B and = as %3D",
	)

	errDatabaseDriver = ReasonError(
		"the database driver refuses the URL: check each setting after the ?, for example " +
			"sslmode and sslrootcert",
	)
	errDatabaseTLSForm = ReasonError("the database URL has a TLS configuration of an unknown form. " + verifyFullFix)
	errDatabaseAllow   = ReasonError("the database URL uses sslmode allow" + acceptFallback)
	errDatabasePrefer  = ReasonError("the database URL uses sslmode prefer or has no sslmode" + acceptFallback)
	errDatabaseCA      = ReasonError("the database URL uses sslmode verify-ca" + acceptInsecure)
	errDatabaseRequire = ReasonError("the database URL uses sslmode require" + acceptInsecure)
	errDatabasePlain   = ReasonError("the database URL uses sslmode disable" + acceptInsecure)
	errDatabaseSocket  = ReasonError("the database URL uses a Unix socket (sslmode unix-socket)" + acceptInsecure)
)

// DatabaseSettings holds the settings that decide whether serve may open its
// database with the transport of the URL.
type DatabaseSettings struct {
	// URL is the value of --database.
	URL string
	// AllowInsecure is the value of --allow-insecure-database.
	AllowInsecure bool
}

// CheckDatabaseURL refuses a PostgreSQL URL whose user part, host or port is
// not clear, before the driver reads it. The caller adds the source of the
// value with NameSource. A value of another form passes: the
// form checks of the caller and of the store refuse it.
func CheckDatabaseURL(value string) error {
	if !IsPostgresURL(value) {
		return nil
	}

	err := pgtransport.CheckURL(value)

	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgtransport.ErrQuery):
		return ByFlag(databaseFlag).Refuse(SourceDefault, ErrDatabaseQuery, err)
	case errors.Is(err, pgtransport.ErrSettingPlace):
		return ByFlag(databaseFlag).Refuse(SourceDefault, ErrDatabaseSettingPlace, err)
	default:
		return ByFlag(databaseFlag).Refuse(SourceDefault, ErrDatabaseUnclear, err)
	}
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

	if err := CheckDatabaseURL(s.URL); err != nil {
		return none, err
	}

	transport, err := pgtransport.Parse(s.URL)
	if err != nil {
		return none, s.parseRefusal(err)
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

// refuse answers the refusal of the transport of s.
func (s DatabaseSettings) refuse(reason ReasonError, cause error) error {
	return ByFlag(databaseFlag).Refuse(SourceDefault, reason, errors.Join(ErrDatabaseTransport, cause))
}

// parseRefusal answers the refusal of a URL that the classifier refused. The
// text of err does not go in it: that text can show a part of the URL.
func (s DatabaseSettings) parseRefusal(err error) error {
	if fallback, ok := errors.AsType[*pgtransport.FallbackError](err); ok {
		if fallback.Mode == "allow" {
			return s.refuse(errDatabaseAllow, err)
		}

		return s.refuse(errDatabasePrefer, err)
	}

	if errors.Is(err, pgtransport.ErrUnknown) {
		return s.refuse(errDatabaseTLSForm, err)
	}

	return ByFlag(databaseFlag).Refuse(SourceDefault, errDatabaseDriver, err)
}

// CheckDatabaseTransport applies the transport rule of the start to t:
// verify-full passes; a weaker mode passes only with s.AllowInsecure. The
// caller logs a warning when a weaker mode passes. An unknown mode fails
// closed, also with s.AllowInsecure. It does not read s.URL.
func CheckDatabaseTransport(s DatabaseSettings, t pgtransport.Transport) error {
	var reason ReasonError

	switch t.Mode {
	case pgtransport.ModeVerifyFull:
		return nil
	case pgtransport.ModeVerifyCA:
		reason = errDatabaseCA
	case pgtransport.ModeRequire:
		reason = errDatabaseRequire
	case pgtransport.ModeDisable:
		reason = errDatabasePlain
	case pgtransport.ModeUnixSocket:
		reason = errDatabaseSocket
	default:
		return s.refuse(errDatabaseTLSForm, pgtransport.ErrUnknown)
	}

	if s.AllowInsecure {
		return nil
	}

	return s.refuse(reason, nil)
}

// DatabaseTransportWarning is the message of the warning that serve logs at
// each start with --allow-insecure-database and a mode below verify-full.
const DatabaseTransportWarning = "the database connection has no verified TLS"
