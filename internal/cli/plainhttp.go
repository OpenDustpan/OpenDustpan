package cli

import (
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

// AllowPlainHTTPFlag is the name of the flag that lets serve listen with
// plain HTTP on an address that is not loopback.
const AllowPlainHTTPFlag = "allow-plain-http"

// ErrPlainHTTP reports a listen address that is not loopback, with no TLS,
// no https public URL and no opt-in. Serve refuses to start with it, and
// doctor fails its check with the same text. The text names the three fixes.
const ErrPlainHTTP = Reason(
	"the address is not a loopback address and has no TLS: set --tls-cert and --tls-key (DUSTPAN_TLS_CERT, DUSTPAN_TLS_KEY), " +
		"or set --public-url (DUSTPAN_PUBLIC_URL) to the https URL of the proxy that ends TLS, " +
		"or set --" + AllowPlainHTTPFlag + " (DUSTPAN_ALLOW_PLAIN_HTTP) to serve plain HTTP",
)

// ListenReason says why serve may listen on an address. The zero value is
// ListenRefused, so a reason that no rule set refuses the address.
type ListenReason int

const (
	// ListenRefused means that no rule lets serve listen on the address.
	ListenRefused ListenReason = iota
	// ListenLoopback means that the address is a loopback address.
	ListenLoopback
	// ListenTLS means that the server has its own TLS.
	ListenTLS
	// ListenProxy means that an https public URL names a proxy that ends TLS.
	ListenProxy
	// ListenPlainHTTPAllowed means that the operator set the opt-in for
	// plain HTTP. Serve starts and logs a warning.
	ListenPlainHTTPAllowed
)

// ListenSettings holds the settings that decide whether serve may listen
// on Address with plain HTTP.
type ListenSettings struct {
	Address string
	// Source is the source of Address, for the text of a refusal.
	Source         Source
	TLSCert        string
	TLSKey         string
	PublicURL      string
	AllowPlainHTTP bool
}

// CheckListenForm refuses a listen address that ListenFault refuses. It
// rejects the value and never changes it.
func CheckListenForm(source Source, listen string) error {
	if reason := ListenFault(listen); reason != "" {
		return ByFlag("listen").Refuse(source, reason, nil)
	}

	return nil
}

// ListenFault answers why listen is not a listen address, or an empty text. The
// host is empty, an IP address or a host name. The port is a number from 0 to
// 65535, or the name of a service that this computer knows, for example http.
// Without these rules, the error of the operating system would show the text.
func ListenFault(listen string) Reason {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" {
		return ErrListenForm
	}

	if _, addrErr := netip.ParseAddr(host); addrErr != nil && host != "" && !listenHostPattern.MatchString(host) {
		return ErrListenForm
	}

	// An address with no host needs no lookup in the network.
	if _, portErr := net.ResolveTCPAddr("tcp", ":"+port); portErr != nil {
		return ErrListenPort
	}

	return ""
}

// listenHostPattern is the form of a host name.
var listenHostPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,252}$`)

// CheckListen answers why serve may listen on s.Address, or an error that
// wraps ErrPlainHTTP. Serve checks the configured address with it before it
// opens the database, and checks the bound address with it again. Doctor
// runs the same rule, so the check of doctor and the start of serve agree.
// The rules come in this order: a loopback address, the TLS pair, an https
// public URL, the opt-in. Any other case is refused.
func CheckListen(s ListenSettings) (ListenReason, error) {
	switch {
	case IsLoopbackListen(s.Address):
		return ListenLoopback, nil
	case strings.TrimSpace(s.TLSCert) != "" && strings.TrimSpace(s.TLSKey) != "":
		return ListenTLS, nil
	case IsHTTPSURL(s.PublicURL):
		return ListenProxy, nil
	case s.AllowPlainHTTP:
		return ListenPlainHTTPAllowed, nil
	default:
		return ListenRefused, ByFlag("listen").Refuse(s.Source, ErrPlainHTTP, nil)
	}
}

// IsLoopbackListen reports whether the listen address names loopback only:
// the name localhost or a loopback IP address. An address with no host,
// like :8080, listens on every interface. An address that it cannot split,
// or a host that is another name, is not loopback.
func IsLoopbackListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || host == "" {
		return false
	}

	if host == "localhost" {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

// IsHTTPSURL reports whether rawURL is an absolute https URL with a host.
// A value that does not parse, another scheme or an empty host is not.
func IsHTTPSURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed == nil {
		return false
	}

	return parsed.Scheme == "https" && parsed.Hostname() != ""
}
