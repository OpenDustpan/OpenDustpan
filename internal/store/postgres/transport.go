package postgres

import (
	"crypto/tls"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/pgtransport"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

var (
	// ErrTransportFallback reports a database URL whose sslmode lets a host
	// fall back to plain text: allow, prefer, or no sslmode, which pgx reads
	// as prefer.
	ErrTransportFallback = pgtransport.ErrFallback
	// ErrTransportUnknown reports a database URL whose parsed TLS
	// configuration has a shape that is not one of the known modes.
	ErrTransportUnknown = pgtransport.ErrUnknown
)

// CheckNoFallback parses url with the pgx pool parser and refuses a host that
// pgx can reach with TLS and also without TLS, and a TLS configuration of an
// unknown shape. It opens no connection. pgx reads the files that the URL
// names (sslrootcert, sslcert, sslkey) during the parse.
func CheckNoFallback(url string) error {
	_, err := ParseTransport(url)

	return err
}

// ParseTransport parses url with the store's own parser and classifies the
// transport of each host. It fails with ErrTransportFallback or
// ErrTransportUnknown as refuseFallback does. It opens no connection.
func ParseTransport(url string) (pgtransport.Transport, error) {
	cfg, _, err := poolConfig(url)
	if err != nil {
		return pgtransport.Transport{}, err
	}

	return pgtransport.Of(&cfg.ConnConfig.Config)
}

// refuseFallback refuses a host of cfg that has one connection attempt with
// TLS and another one without TLS. pgx makes such a pair for sslmode prefer
// (TLS first) and allow (plain text first). It also refuses a TLS
// configuration of a shape that pgx makes for no known mode, and a nil
// configuration. The check reads the parsed configuration, not the URL text,
// so PGSSLMODE and a service file count as pgx applies them. A Unix socket
// has no TLS attempt, so it passes. The store accepts every other mode: the
// SDK opener and the commands decide whether a mode below verify-full may
// start.
func refuseFallback(cfg *pgconn.Config) error {
	_, err := pgtransport.Of(cfg)

	return err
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

// handshakeError answers err of the first connection of the pool. A failure
// on the TLS version names the host that needs a key. pgx does not say which
// host of a URL with more hosts refused, so the error then names each host
// that requires TLS 1.3, and does not name one host as the cause.
func handshakeError(err error, policy tlspolicy.Policy, cfg *pgconn.Config) error {
	if cfg == nil {
		return err
	}

	strict := strictTLSHosts(policy, cfg)

	if len(strict) == 1 {
		return tlspolicy.WrapHandshake(err, strict[0], "--tls12-destinations")
	}

	primary := databaseAddress(cfg.Host, cfg.Port)
	wrapped := tlspolicy.WrapHandshake(err, primary, "--tls12-destinations")

	if len(strict) == 0 || !errors.Is(wrapped, tlspolicy.ErrVersionRefused) {
		return wrapped
	}

	return fmt.Errorf(
		"%w: TLS handshake with a host of the database URL: TLS 1.2 is not allowed for these %d hosts: %s: "+
			"set --tls12-destinations to the host:port that speaks only TLS 1.2: %w",
		tlspolicy.ErrVersionRefused, len(strict), strings.Join(strict, ", "), err,
	)
}

// strictTLSHosts answers the host:port of each host of cfg that uses TLS and
// for which policy requires TLS 1.3, in the order of the URL, once each.
func strictTLSHosts(policy tlspolicy.Policy, cfg *pgconn.Config) []string {
	if cfg == nil {
		return nil
	}

	seen := map[string]bool{}
	out := []string{}
	add := func(host string, port uint16, hasTLS bool) {
		key := databaseAddress(host, port)
		if !hasTLS || seen[key] || policy.MinVersionFor(key) < tls.VersionTLS13 {
			return
		}

		seen[key] = true
		out = append(out, stripControl(key))
	}

	add(cfg.Host, cfg.Port, cfg.TLSConfig != nil)

	for _, fallback := range cfg.Fallbacks {
		if fallback != nil {
			add(fallback.Host, fallback.Port, fallback.TLSConfig != nil)
		}
	}

	return out
}
