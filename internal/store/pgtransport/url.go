package pgtransport

import (
	"errors"
	"net/url"
	"slices"
	"strconv"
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
// ErrUnclear before the driver sees a URL whose parts are not clear, and with
// ErrDriver when the driver refuses the URL. No error holds a part of the URL.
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

// CheckURL refuses a PostgreSQL URL with ErrUnclear when its parts are not
// clear. It never repairs the URL, because each repair is a guess about the
// password. The rules are:
//
//   - The URL has at most one @, and the @ stands before the path and the
//     query. An @ in another place must have the form %40.
//   - The URL has no #, no space and no control character.
//   - Each host is a name, an IPv4 address or an IPv6 address in brackets,
//     and each port is a number from 1 to 65535.
//   - Each item of the query is <name>=<value>.
func CheckURL(raw string) error {
	_, rest, ok := strings.Cut(raw, "://")
	if !ok || strings.ContainsFunc(rest, func(r rune) bool { return r == '#' || r <= ' ' || r == 0x7f }) {
		return ErrUnclear
	}

	authority := rest
	if end := strings.IndexAny(rest, "/?"); end >= 0 {
		authority = rest[:end]
	}

	if strings.Count(rest, "@") != strings.Count(authority, "@") || strings.Count(authority, "@") > 1 {
		return ErrUnclear
	}

	at := strings.Index(authority, "@") + 1
	user, hosts := authority[:at], authority[at:]

	// A URL with no host names it in the query, for example a Unix socket.
	if hosts != "" &&
		slices.ContainsFunc(strings.Split(hosts, ","), func(host string) bool { return !clearHost(host) }) {
		return ErrUnclear
	}

	// The parser refuses a % with no two hex digits after it, and a character
	// that the user part cannot hold. Its error shows a part of the URL, so
	// the refusal does not wrap it. The hosts are checked above, and the
	// parser does not know a list of hosts, so it gets one fixed host.
	parsed, err := url.Parse("postgres://" + user + "host" + rest[len(authority):])
	if err != nil || !clearQuery(parsed.RawQuery) {
		return ErrUnclear
	}

	return nil
}

// clearHost reports whether text is a host with an optional port.
func clearHost(text string) bool {
	host, port, hasPort := strings.Cut(text, ":")

	if inside, isIPv6 := strings.CutPrefix(text, "["); isIPv6 {
		var rest string

		var closed bool

		host, rest, closed = strings.Cut(inside, "]")
		if !closed || strings.Trim(host, "0123456789abcdefABCDEF:.") != "" {
			return false
		}

		port, hasPort = strings.CutPrefix(rest, ":")
		if rest != "" && !hasPort {
			return false
		}
	} else if strings.ContainsFunc(host, func(r rune) bool { return !hostRune(r) }) {
		return false
	}

	return host != "" && (!hasPort || clearPort(port))
}

// clearPort reports whether text is a number from 1 to 65535.
func clearPort(text string) bool {
	n, err := strconv.ParseUint(text, 10, 16)

	return err == nil && n > 0
}

// hostRune reports whether r can stand in a host name or an IPv4 address.
func hostRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_'
}

// clearQuery reports whether each item of the query has a name and a value,
// and the encoding of each is valid.
func clearQuery(raw string) bool {
	if raw == "" {
		return true
	}

	for item := range strings.SplitSeq(raw, "&") {
		if name, _, ok := strings.Cut(item, "="); !ok || name == "" {
			return false
		}
	}

	_, err := url.ParseQuery(raw)

	return err == nil
}
