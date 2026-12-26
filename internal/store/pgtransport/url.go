package pgtransport

import (
	"errors"
	"net/url"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrUnclear reports a database URL in which the user part, the host or the
// port is not clear. The driver takes the text after the first @ as the host,
// so a part of a password that is not encoded can become the host, the port
// or the database name, and an error or a log line then shows it. The text
// holds no part of the URL.
var ErrUnclear = errors.New(
	"the user part, the host or the port of the database URL is not clear: encode @ as %40 in the password, " +
		"and encode each other character that is not a letter or a digit in it too, for example / as %2F",
)

// ErrQuery reports a database URL whose query is not clear. The driver reads a ;
// and a # as a part of a value, and net/url does not, so the checks of the
// server would not see each setting that the driver uses.
var ErrQuery = errors.New(
	"a setting after the ? of the database URL is not clear: write ?<name>=<value>&<name>=<value>, " +
		"remove a space at the end, and write # as %23, ; as %3B, % as %25 and a space as %20",
)

// ErrSettingPlace reports a database URL with a setting before the ?. The driver
// and net/url then read the setting as a part of the user name, of the host or of
// the name of the database, which a connection error, a warning and a check show.
var ErrSettingPlace = errors.New(
	"the database URL has a &, a ; or a = in the user name, in the host or in the name of the database: " +
		"write a login as <user>:<password>@ before the host, and " +
		"write ? before the first setting. In the user name and in the name of the database, " +
		"write & as %26, ; as %3B and = as %3D",
)

// ErrDriver reports a database URL that the driver does not accept.
var ErrDriver = errors.New(
	"the database driver refuses the URL: check each setting after the ?, for example sslmode and sslrootcert",
)

// driverError is ErrDriver with the error of the driver as its cause. The
// driver shows the URL in its error and removes only the password of the user
// part, not a password in the query. So the text holds only the error number
// of the operating system, for example for a file that is not there.
type driverError struct {
	cause error
}

// Error answers the text without a part of the URL.
func (e *driverError) Error() string {
	if number, ok := errors.AsType[syscall.Errno](e.cause); ok {
		return ErrDriver.Error() + " (" + number.Error() + ")"
	}

	return ErrDriver.Error()
}

// Unwrap answers ErrDriver and the error of the driver.
func (e *driverError) Unwrap() []error { return []error{ErrDriver, e.cause} }

// ParseConfig parses url with the parser of the driver. It fails with
// ErrUnclear or ErrQuery before the driver sees a URL that CheckURL refuses, and
// with ErrDriver when the driver refuses the URL. No error holds a part of the URL.
func ParseConfig(raw string) (*pgxpool.Config, error) {
	if err := CheckURL(raw); err != nil {
		return nil, err
	}

	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		return nil, &driverError{cause: err}
	}

	return cfg, nil
}

// CheckURL refuses a PostgreSQL URL that the driver and net/url read in
// different ways, and one that net/url cannot parse. A part of a password can
// then become the host, the port or a setting. It accepts every other form, also
// one that the driver refuses later. It never repairs the URL, because each
// repair is a guess about the password. The rules are:
//
//   - The URL has no #, no space and no control character. net/url starts the
//     fragment at a #, and the driver does not. The driver drops a space at the
//     end of a part.
//   - The login has at most one @. net/url ends it at the last @, and the driver
//     at the first one.
//   - A ? before the first / has no @ between the two. The driver ends the login
//     there, and net/url starts the query at the ?.
//   - The path has no @. Both read such a URL in the same way, but the common
//     cause is a / in the password: the rest of the password then becomes the
//     name of the database, which errors show.
//   - The user name, the hosts and the path have no &, ; or =. Both read such a
//     URL in the same way, but the common cause is a missing ? or a list of
//     settings in the place of the login: a setting such as the password then
//     becomes a part of a name that errors show. The password can have these
//     characters, because no error shows it.
//   - A host has no other character that no host name can have, for example !.
//   - net/url parses the login, each host with its port, the path and the query.
//   - The name of each setting in the query is a name of PostgreSQL. A second ? or
//     a ? in the wrong place makes another name.
func CheckURL(raw string) error {
	_, rest, ok := strings.Cut(raw, "://")
	front, query, _ := strings.Cut(rest, "?")

	if !ok || strings.ContainsFunc(front, unclearRune) {
		return ErrUnclear
	}

	authority, path, hasPath := strings.Cut(front, "/")

	if strings.Count(authority, "@") > 1 || strings.Contains(path, "@") ||
		!hasPath && loginInQuery(authority, query) {
		return ErrUnclear
	}

	if err := checkNames(authority, path); err != nil {
		return err
	}

	return checkQuery(query)
}

// checkNames refuses a setting in the user name, in the place of a host or in the
// path, and a text that is not a list of hosts.
func checkNames(authority, path string) error {
	at := strings.Index(authority, "@") + 1
	hosts := authority[at:]

	// The user name ends at the first :, for net/url and for the driver.
	user, _, _ := strings.Cut(authority[:at], ":")

	// This check comes before the parse of the hosts, because its reason names
	// the mistake: net/url can refuse the same text as a wrong port.
	if strings.ContainsAny(user+hosts+path, "&;=") {
		return ErrSettingPlace
	}

	if strings.ContainsFunc(hosts, func(r rune) bool { return !hostRune(r) }) || !hostsParse(authority, path) {
		return ErrUnclear
	}

	return nil
}

// checkQuery refuses a query that does not parse, and a setting with a name that
// PostgreSQL cannot have.
func checkQuery(query string) error {
	settings, err := url.ParseQuery(query)
	if err != nil || strings.ContainsFunc(query, unclearRune) {
		return ErrQuery
	}

	for name := range settings {
		if name == "" || strings.ContainsFunc(name, func(r rune) bool { return !settingRune(r) }) {
			return ErrQuery
		}
	}

	return nil
}

// hostRune reports whether r can stand in the list of the hosts and their ports:
// in a name, also one with letters outside ASCII, in an IP address, in brackets,
// or in an encoded zone. net/url accepts more, for example ! and *, which are
// more likely a part of a password.
func hostRune(r rune) bool {
	return settingRune(r) && r != '$' || r > '~' || strings.ContainsRune("-~:[]%,", r)
}

// settingRune reports whether r can stand in the name of a setting of
// PostgreSQL.
func settingRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '$'
}

// unclearRune reports a character that net/url and the driver read in different
// ways in each part of the URL: a #, a space or a control character.
func unclearRune(r rune) bool { return r == '#' || r <= ' ' || r == 0x7f }

// loginInQuery reports whether the driver ends the login in the query of a URL
// with no path. It looks for the @ up to the first /, also in the query, when
// the login did not end before.
func loginInQuery(authority, query string) bool {
	beforeSlash, _, _ := strings.Cut(query, "/")

	return !strings.Contains(authority, "@") && strings.Contains(beforeSlash, "@")
}

// hostsParse reports whether net/url parses the login and the path with each
// host of the list. net/url does not know a list of hosts, so it gets each host
// alone. Its error shows a part of the URL, so no caller gets it.
func hostsParse(authority, path string) bool {
	at := strings.Index(authority, "@") + 1

	for host := range strings.SplitSeq(authority[at:], ",") {
		if _, err := url.Parse("postgres://" + authority[:at] + host + "/" + path); err != nil {
			return false
		}
	}

	return true
}
