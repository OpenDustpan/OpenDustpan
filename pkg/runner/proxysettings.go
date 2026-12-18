package runner

import (
	"context"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The fields of the proxy settings in a request, and the rule of a range.
const (
	fieldAllowedRanges = "allowedRanges"
	fieldUpstreamProxy = "upstreamProxy"
	rangeRule          = "use network ranges in CIDR form with no host bits, for example 10.0.0.0/8. " +
		"Do not use a range that is too wide or that opens a blocked address."
)

// MaxProxyRanges is the most private ranges that one pool may allow. A save
// with more ranges fails with ErrInvalid.
const MaxProxyRanges = 64

// ProxySettings are the settings of the job proxy of one pool: the private
// ranges that the proxy may open and the upstream proxy, if the pool names
// one. A value of this type is checked: NewProxySettings is the only way to
// make one with values. The zero value is the default of a pool with no row:
// no range and no upstream proxy.
type ProxySettings struct {
	ranges      []string
	upstreamURL string
}

// NewProxySettings checks the ranges and the upstream URL and returns the
// settings. An empty upstreamURL means no upstream proxy. It returns
// ErrInvalid for a range that egress.ParseAllowedRanges refuses, a range with
// a host bit, more than MaxProxyRanges ranges, and an upstream URL that is
// not an http or https URL with a host that the job proxy may open. The
// errors never repeat a range or the upstream URL.
func NewProxySettings(ranges []string, upstreamURL string) (ProxySettings, error) {
	if len(ranges) > MaxProxyRanges {
		return ProxySettings{}, NewFieldRangeError(fieldAllowedRanges, "ranges", 0, MaxProxyRanges)
	}

	if _, err := egress.ParseAllowedRanges(ranges); err != nil {
		return ProxySettings{}, NewFieldError(fieldAllowedRanges, rangeRule)
	}

	for _, s := range ranges {
		// Defense in depth: a range with a host bit is refused here. The
		// parser masks it, so the text is checked, not the parsed prefix, so
		// that a stored range is never wider than the operator wrote.
		p, err := netip.ParsePrefix(s)
		if err != nil || p != p.Masked() {
			return ProxySettings{}, NewFieldError(fieldAllowedRanges, rangeRule)
		}
	}

	if err := checkUpstreamURL(upstreamURL); err != nil {
		return ProxySettings{}, err
	}

	return ProxySettings{ranges: append([]string(nil), ranges...), upstreamURL: upstreamURL}, nil
}

// AllowedRanges returns a copy of the private ranges of the settings.
func (s ProxySettings) AllowedRanges() []string {
	return append([]string(nil), s.ranges...)
}

// UpstreamURL returns the upstream proxy URL, or the empty string for none.
func (s ProxySettings) UpstreamURL() string {
	return s.upstreamURL
}

// checkUpstreamURL accepts an empty URL, and an http or https URL with a host
// and no user information or fragment. A literal host is checked with the
// same rule as a range: an address that no range opens is refused.
func checkUpstreamURL(raw string) error {
	if raw == "" {
		return nil
	}

	if len(raw) > maxUpstreamURLBytes {
		return NewFieldRangeError(fieldUpstreamProxy, "bytes", 1, maxUpstreamURLBytes)
	}

	u, err := url.Parse(raw)
	if err != nil {
		return NewFieldError(fieldUpstreamProxy, "use an http or https URL with a host.")
	}

	if u.Scheme != schemeHTTP && u.Scheme != schemeHTTPS {
		return NewFieldError(fieldUpstreamProxy, "use an http or https URL.")
	}

	if u.User != nil {
		return NewFieldError(
			fieldUpstreamProxy,
			"use a URL with no user information. Set upstreamCredential for the user name and the password.",
		)
	}

	if u.Fragment != "" || strings.Contains(raw, "#") {
		return NewFieldError(fieldUpstreamProxy, "use a URL with no fragment.")
	}

	if !validUpstreamPort(u.Port()) {
		return NewFieldError(fieldUpstreamProxy, "use a port from 1 to 65535, or no port.")
	}

	return checkUpstreamHost(u.Hostname())
}

// checkUpstreamHost checks the host of the upstream URL: a DNS name in the
// letters-digits-hyphens form, or an address that an allowed range opens.
func checkUpstreamHost(host string) error {
	if host == "" {
		return NewFieldError(fieldUpstreamProxy, "use a URL with a host.")
	}

	a, addrErr := netip.ParseAddr(host)
	if addrErr != nil && !validHostName(host) {
		// The rule holds fixed text: the answer never repeats the host.
		return NewFieldError(
			fieldUpstreamProxy,
			"use a host name of 1 to 253 characters with letters, digits and hyphens, or an IP address.",
		)
	}

	if addrErr == nil {
		// Defense in depth: the job proxy checks the resolved address too; this
		// check stops a literal that no range opens at the save.
		if err := egress.CheckAllowedRange(netip.PrefixFrom(a, a.BitLen())); err != nil {
			return NewFieldError(fieldUpstreamProxy, "use a host name, or an address that an allowed range opens.")
		}
	}

	return nil
}

// maxUpstreamURLBytes is the longest upstream proxy URL that a save accepts.
const maxUpstreamURLBytes = 2048

// maxUpstreamPort is the highest port of an upstream proxy URL.
const maxUpstreamPort = 65535

// validUpstreamPort reports whether port, the port of a parsed URL, is empty
// or holds only digits with a value from 1 to maxUpstreamPort.
func validUpstreamPort(port string) bool {
	if port == "" {
		return true
	}

	if len(port) > len("65535") || !allDigits(port) {
		return false
	}

	n, err := strconv.Atoi(port)

	return err == nil && n >= 1 && n <= maxUpstreamPort
}

// Limits of a DNS name (RFC 1035): 253 characters in all, 63 in a label.
const (
	maxHostNameBytes = 253
	maxHostLabelSize = 63
)

// validHostName reports whether host is a DNS name in the letters, digits,
// hyphens (LDH) form: labels of 1 to 63 characters that do not start or end
// with a hyphen, and at most 253 characters in all. One trailing dot, the
// root label of a full name, is allowed. An underscore, a second trailing dot
// and every other byte are refused. A name whose last label is a number, in
// decimal or with a 0x prefix, is refused: some resolvers read such a name as
// an IPv4 address, for example "127.1" or "0x7f.0.0.1", and the range check
// of an address literal must not be skipped.
func validHostName(host string) bool {
	host = strings.TrimSuffix(host, ".")

	if host == "" || len(host) > maxHostNameBytes {
		return false
	}

	last := ""

	for label := range strings.SplitSeq(host, ".") {
		if !validHostLabel(label) {
			return false
		}

		last = label
	}

	return !numericLabel(last)
}

// numericLabel reports whether label is a number as an IPv4 parser reads a
// part of an address: only decimal digits, or 0x or 0X and hex digits.
func numericLabel(label string) bool {
	if len(label) >= 2 && label[0] == '0' && (label[1] == 'x' || label[1] == 'X') {
		return strings.Trim(label[2:], "0123456789abcdefABCDEF") == ""
	}

	return allDigits(label)
}

// allDigits reports whether s holds only the decimal digits 0 to 9.
func allDigits(s string) bool {
	return strings.Trim(s, "0123456789") == ""
}

// ProxySettingsRecord is the stored row of the proxy settings of one pool.
// Credential holds the sealed credential as the store keeps it, or nothing
// for none. The store never returns it unsealed. In a save, Version is the
// version that the caller read.
type ProxySettingsRecord struct {
	Settings   ProxySettings
	Credential []byte
	Version    int64
	UpdatedBy  string
	UpdatedAt  time.Time
}

// PoolProxyStore is the persistence port of the proxy settings of a pool.
type PoolProxyStore interface {
	// ProxySettings returns the record of the pool poolID. It returns
	// ErrNotFound when the pool has no row.
	ProxySettings(ctx context.Context, poolID string) (ProxySettingsRecord, error)
	// SetProxySettings replaces the row of the pool poolID when rec.Version is
	// the stored version (0 for a pool with no row). In one transaction it checks
	// the fence f, writes the row and writes the audit entry. It returns the
	// stored record with the new version. It returns ErrNotFound for a pool
	// that does not exist, ErrConflict for a stale version, namespace.ErrFenced
	// for a stale fence and ErrInvalid for a settings value that the
	// constructor did not make.
	SetProxySettings(
		ctx context.Context, f namespace.Fence, poolID string, rec ProxySettingsRecord, e audit.Entry,
	) (ProxySettingsRecord, error)
}

// validHostLabel reports whether label has 1 to 63 letters, digits and
// hyphens and does not start or end with a hyphen.
func validHostLabel(label string) bool {
	if label == "" || len(label) > maxHostLabelSize || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}

	for i := range len(label) {
		if !ldhByte(label[i]) {
			return false
		}
	}

	return true
}

// ldhByte reports whether c is an ASCII letter, a digit or a hyphen.
func ldhByte(c byte) bool {
	return c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
