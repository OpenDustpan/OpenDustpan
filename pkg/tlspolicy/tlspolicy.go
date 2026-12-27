// Package tlspolicy holds the TLS version policy: TLS 1.3 by default, with an
// explicit exception that allows TLS 1.2 for all connections of a process or
// for one outgoing destination. TLS 1.2 is the floor: no value of a Policy is
// lower than TLS 1.2.
//
// The package imports only the standard library, so that the launcher
// packages can import it.
package tlspolicy

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// ErrVersionRefused reports a handshake that fails on the TLS version because
// the destination does not allow TLS 1.2. WrapHandshake wraps it.
var ErrVersionRefused = errors.New("TLS 1.2 is not allowed for this destination")

// ErrBadKey reports a destination key that is not an exact host:port. New
// wraps it with the rule that the key breaks.
var ErrBadKey = errors.New("invalid TLS 1.2 destination key")

// Policy is the TLS version policy of a process. Its zero value gives TLS 1.3
// for every destination and for the listener. Build a Policy with New.
type Policy struct {
	allowAll bool
	keys     map[string]struct{}
}

// New builds a Policy. When allowAll is set, every connection of the process
// may use TLS 1.2. Each entry of destinations is an exact host:port key that
// allows TLS 1.2 for one outgoing destination. New returns an error that wraps
// ErrBadKey for a key that is not an exact host:port, or for a key that is
// listed twice.
func New(allowAll bool, destinations []string) (Policy, error) {
	keys := make(map[string]struct{}, len(destinations))

	for _, raw := range destinations {
		key, err := normalizeKey(raw)
		if err != nil {
			return Policy{}, err
		}

		if _, dup := keys[key]; dup {
			return Policy{}, fmt.Errorf("%w: %q is listed twice", ErrBadKey, raw)
		}

		keys[key] = struct{}{}
	}

	return Policy{allowAll: allowAll, keys: keys}, nil
}

// MinVersionFor answers the lowest TLS version for a connection to hostport.
// It answers TLS 1.2 when allowAll is set or when hostport is a key of the
// policy, else TLS 1.3. A value that does not parse as host:port answers
// TLS 1.3, also when allowAll is set, so that a bad value fails closed.
func (p Policy) MinVersionFor(hostport string) uint16 {
	key, err := normalizeKey(hostport)
	if err != nil {
		return tls.VersionTLS13
	}

	if p.allowAll {
		return tls.VersionTLS12
	}

	if _, ok := p.keys[key]; ok {
		return tls.VersionTLS12
	}

	return tls.VersionTLS13
}

// Listener answers the lowest TLS version of the listener of the process. Only
// allowAll changes it: a destination key never changes the listener.
func (p Policy) Listener() uint16 {
	if p.allowAll {
		return tls.VersionTLS12
	}

	return tls.VersionTLS13
}

// WrapHandshake answers err for a handshake with dest that failed. When err is
// a failure on the TLS version, it answers an error that wraps
// ErrVersionRefused and names dest and setting, the setting that allows TLS 1.2
// for dest. For another error it answers err as it is. For a nil error it
// answers nil.
func WrapHandshake(err error, dest, setting string) error {
	if err == nil {
		return nil
	}

	if !isVersionFailure(err) {
		return err
	}

	return refusedError{dest: dest, setting: setting, cause: err}
}

// refusedError is the error of a handshake that fails on the TLS version.
type refusedError struct {
	dest    string
	setting string
	cause   error
}

// Error answers the text of the error. It names the destination and the
// setting, and holds no other value.
func (e refusedError) Error() string {
	return fmt.Sprintf(
		"TLS handshake with %s: TLS 1.2 is not allowed for this destination: set %s %s",
		e.dest, e.setting, e.dest,
	)
}

// Unwrap answers ErrVersionRefused and the error that the handshake returned.
func (e refusedError) Unwrap() []error {
	return []error{ErrVersionRefused, e.cause}
}

// RefusalText answers the text of the error of WrapHandshake that err wraps, and
// not the text of the errors around it. That text holds the destination and the
// setting that the caller of WrapHandshake gave, and no value of the peer. It
// answers false when err wraps no such error.
func RefusalText(err error) (string, bool) {
	refused, ok := errors.AsType[refusedError](err)
	if !ok {
		return "", false
	}

	return refused.Error(), true
}

// isVersionFailure reports whether err is a handshake failure on the TLS version.
// It matches the alert that the peer sends, and the error that a client returns
// when the server selects a version that the client did not offer. It matches
// text, because some client libraries keep only the text of the error.
//
// An error about a certificate is never a version failure. Its text can quote a
// name that the peer chooses, and that name must not give the advice to allow
// TLS 1.2.
func isVersionFailure(err error) bool {
	text := err.Error()

	if strings.Contains(text, "certificate") || strings.Contains(text, "x509:") {
		return false
	}

	return strings.Contains(text, "protocol version not supported") ||
		strings.Contains(text, "server selected unsupported protocol version")
}

// normalizeKey answers the key of raw in its normal form: a lower-case DNS
// name or a canonical IP literal, a colon and a port from 1 to 65535. It
// refuses every other form with an error that wraps ErrBadKey and names the
// rule.
func normalizeKey(raw string) (string, error) {
	// Defense in depth: the host allowlist below refuses these forms too. These
	// checks stay so that a change to the allowlist cannot admit a wildcard or a
	// CIDR range.
	if strings.Contains(raw, "*") {
		return "", fmt.Errorf("%w: %q: a wildcard is not allowed", ErrBadKey, raw)
	}

	if strings.Contains(raw, "/") {
		return "", fmt.Errorf("%w: %q: a CIDR range is not allowed", ErrBadKey, raw)
	}

	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		return "", fmt.Errorf("%w: %q: the key needs an exact host:port", ErrBadKey, raw)
	}

	host = strings.ToLower(host)

	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	} else if !isDNSName(host) {
		return "", fmt.Errorf("%w: %q: the host is not a DNS name or an IP literal", ErrBadKey, raw)
	}

	// Defense in depth: the parser above rejects a port that is not a number;
	// the range check stays so that port 0 and a port above 65535 never match.
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return "", fmt.Errorf("%w: %q: the port must be 1 to 65535", ErrBadKey, raw)
	}

	return net.JoinHostPort(host, strconv.FormatUint(number, 10)), nil
}

// isDNSName reports whether host is a lower-case DNS name: labels of letters,
// digits and hyphens, separated by single dots. A label has 1 to 63 characters
// and does not start or end with a hyphen. The whole name has at most 253
// characters.
func isDNSName(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}

	for label := range strings.SplitSeq(host, ".") {
		if !isDNSLabel(label) {
			return false
		}
	}

	return true
}

// isDNSLabel reports whether label has 1 to 63 letters, digits or hyphens, and
// does not start or end with a hyphen.
func isDNSLabel(label string) bool {
	if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}

	for i := range len(label) {
		c := label[i]

		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-':
		default:
			return false
		}
	}

	return true
}
