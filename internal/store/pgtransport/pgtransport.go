// Package pgtransport classifies the transport of a PostgreSQL connection
// configuration: the TLS mode that the driver applies to each host of a
// database URL. It reads the parsed configuration, not the URL text, so the
// PGSSLMODE variable, sslrootcert=system and sslnegotiation=direct count as
// the driver applies them. It opens no connection.
//
// The package holds no rule about which mode the server accepts. The store,
// the SDK opener and the commands each apply their own rule to the answer.
package pgtransport

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Mode is the effective transport of one host of a PostgreSQL connection.
type Mode string

// The modes, from the strongest to the weakest.
const (
	// ModeVerifyFull is TLS that checks the certificate chain and the host
	// name.
	ModeVerifyFull Mode = "verify-full"
	// ModeVerifyCA is TLS that checks the certificate chain, but not the host
	// name. sslmode=require with sslrootcert is the same.
	ModeVerifyCA Mode = "verify-ca"
	// ModeRequire is TLS that accepts any certificate.
	ModeRequire Mode = "require"
	// ModeUnixSocket is a Unix socket. The driver ignores sslmode for a Unix
	// socket, so it never has TLS.
	ModeUnixSocket Mode = "unix-socket"
	// ModeDisable is plain text.
	ModeDisable Mode = "disable"
)

// modeOrder lists the modes from the strongest to the weakest.
func modeOrder() []Mode {
	return []Mode{ModeVerifyFull, ModeVerifyCA, ModeRequire, ModeUnixSocket, ModeDisable}
}

// rank orders the modes from the strongest (0) to the weakest. An unknown
// mode counts as weaker than every known mode, so it fails closed.
func (m Mode) rank() int {
	order := modeOrder()
	if i := slices.Index(order, m); i >= 0 {
		return i
	}

	return len(order)
}

// Transport is the effective transport of a connection configuration: the
// weakest mode of its hosts and the first host with that mode.
type Transport struct {
	Mode Mode
	Host string
}

// Verified reports whether each host of the configuration uses TLS that
// checks the certificate chain and the host name.
func (t Transport) Verified() bool {
	return t.Mode == ModeVerifyFull
}

var (
	// ErrFallback reports a configuration in which a host can fall back to
	// plain text: sslmode allow, prefer, or no sslmode, which the driver
	// reads as prefer.
	ErrFallback = errors.New("the database URL can fall back to plain text")
	// ErrUnknown reports a configuration with a TLS shape that is not one of
	// the known modes.
	ErrUnknown = errors.New("the database URL has a TLS configuration of an unknown form")
)

// FallbackError names the effective sslmode and the host of a configuration
// that can fall back to plain text. It holds no other part of the URL.
type FallbackError struct {
	Mode string
	Host string
}

// Error answers the text of the refusal with the one fix.
func (e *FallbackError) Error() string {
	return fmt.Sprintf(
		"the database URL uses sslmode %s for host %s, which can fall back to plain text. "+
			"Set sslmode=verify-full in the database URL, with sslrootcert=<file> for a private CA. "+
			"To accept a connection without verified TLS, set sslmode=disable, require or verify-ca",
		e.Mode, e.Host,
	)
}

// Unwrap answers ErrFallback.
func (e *FallbackError) Unwrap() error { return ErrFallback }

// Parse parses url with the pgx pool parser and classifies the result with
// Of. It opens no connection. pgx reads the files that the URL names
// (sslrootcert, sslcert, sslkey) during the parse. The parse error of pgx
// hides the password of the URL.
func Parse(url string) (Transport, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return Transport{}, fmt.Errorf("parse the database URL: %w", err)
	}

	return Of(&cfg.ConnConfig.Config)
}

// attempts holds the connection attempts that the driver makes for one host.
type attempts struct {
	host     string
	firstTLS bool
	plain    int
	tls      []*tls.Config
}

// Of classifies each host of cfg and answers the weakest mode. A host with
// one attempt with TLS and another one without TLS fails with a
// *FallbackError that wraps ErrFallback. A TLS configuration of a shape that
// the driver does not make for a known mode fails with ErrUnknown. A nil
// configuration fails with ErrUnknown.
func Of(cfg *pgconn.Config) (Transport, error) {
	if cfg == nil {
		return Transport{}, fmt.Errorf("%w: no connection configuration", ErrUnknown)
	}

	order := []string{}
	hosts := map[string]attempts{}
	add := func(host string, port uint16, config *tls.Config) {
		key := address(host, port)

		a, ok := hosts[key]
		if !ok {
			a = attempts{host: host, firstTLS: config != nil, plain: 0, tls: nil}
			order = append(order, key)
		}

		if config == nil {
			a.plain++
		} else {
			a.tls = append(a.tls, config)
		}

		hosts[key] = a
	}

	add(cfg.Host, cfg.Port, cfg.TLSConfig)

	for _, fallback := range cfg.Fallbacks {
		if fallback == nil {
			continue
		}

		add(fallback.Host, fallback.Port, fallback.TLSConfig)
	}

	weakest := Transport{Mode: ModeVerifyFull, Host: ""}
	first := true

	for _, key := range order {
		mode, err := hostMode(key, hosts[key])
		if err != nil {
			return Transport{}, err
		}

		if first || mode.rank() > weakest.Mode.rank() {
			weakest = Transport{Mode: mode, Host: stripControl(key)}
			first = false
		}
	}

	return weakest, nil
}

// hostMode classifies the attempts of the host at key.
func hostMode(key string, a attempts) (Mode, error) {
	switch {
	case a.plain > 0 && len(a.tls) > 0:
		mode := "allow"
		if a.firstTLS {
			mode = "prefer"
		}

		return "", &FallbackError{Mode: mode, Host: stripControl(key)}
	case len(a.tls) == 0 && strings.HasPrefix(a.host, "/"):
		return ModeUnixSocket, nil
	case len(a.tls) == 0:
		return ModeDisable, nil
	}

	weakest := ModeVerifyFull

	for _, config := range a.tls {
		mode, err := tlsMode(config)
		if err != nil {
			return "", fmt.Errorf("%w: host %s", err, stripControl(key))
		}

		if mode.rank() > weakest.rank() {
			weakest = mode
		}
	}

	return weakest, nil
}

// tlsMode classifies one TLS configuration by the shape that pgx makes for
// each sslmode. Any other shape fails closed with ErrUnknown.
func tlsMode(config *tls.Config) (Mode, error) {
	// Fail closed: Of puts no nil configuration in the TLS list, and a nil
	// one still answers ErrUnknown.
	if config == nil || config.VerifyConnection != nil {
		return "", ErrUnknown
	}

	switch {
	case !config.InsecureSkipVerify && config.VerifyPeerCertificate == nil && config.ServerName != "":
		return ModeVerifyFull, nil
	case config.InsecureSkipVerify && config.VerifyPeerCertificate != nil:
		return ModeVerifyCA, nil
	case config.InsecureSkipVerify && config.VerifyPeerCertificate == nil:
		return ModeRequire, nil
	}

	return "", ErrUnknown
}

// address answers the key of a host in an error and a log line: the path of
// a Unix socket, else host:port with the host in lower case.
func address(host string, port uint16) string {
	if strings.HasPrefix(host, "/") {
		return host
	}

	return net.JoinHostPort(strings.ToLower(host), strconv.Itoa(int(port)))
}

// stripControl removes the control characters of s, so a host name of the URL
// cannot add a line to a log or an error text.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}

		return r
	}, s)
}
