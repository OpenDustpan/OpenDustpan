// Package headerauth is the adapter of the trusted header: a
// session.RequestMethod that reads the identity of a person from a request
// that a trusted proxy sends.
//
// The method has two layers. The peer of the request must be in the proxy
// list of the provider, which is separate from the proxy list that the
// server uses to read the client address. The request must also carry a JWT
// that the keys of the issuer sign. A header with no signature never names a
// person.
package headerauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/trustrule"
)

// Mode is the mode of a header provider.
type Mode string

// ModeJWT reads a signed JWT from the user header. It is the only mode.
const ModeJWT Mode = "jwt"

// Preset fills the header name, the key URL and the issuer of a known
// proxy.
type Preset string

// Presets of a header provider.
const (
	// PresetCustom is a custom issuer with a JWKS URL.
	PresetCustom Preset = session.HeaderPresetCustom
	// PresetGoogleIAP is Google Cloud Identity-Aware Proxy.
	PresetGoogleIAP Preset = session.HeaderPresetGoogleIAP
	// PresetAWSALB is the AWS Application Load Balancer.
	PresetAWSALB Preset = session.HeaderPresetAWSALB
)

// Values of the presets.
const (
	// GoogleIAPHeader is the header that Google IAP sends.
	GoogleIAPHeader = "X-Goog-Iap-Jwt-Assertion"
	// GoogleIAPIssuer is the issuer of the JWT of Google IAP.
	GoogleIAPIssuer = "https://cloud.google.com/iap"
	// GoogleIAPKeyURL is the JWKS URL of Google IAP.
	GoogleIAPKeyURL = "https://www.gstatic.com/iap/verify/public_key-jwk"
	// AWSALBHeader is the header that the AWS ALB sends.
	AWSALBHeader = "X-Amzn-Oidc-Data"
)

// maxALBClientID is the longest client ID of the AWS ALB, in bytes.
const maxALBClientID = 1024

// ErrConfig reports a configuration of the method that is not valid.
var ErrConfig = errors.New("trusted header configuration is not valid")

// albKeyIDPattern is the allowlist of a key ID of the AWS ALB. The key ID
// goes into the key URL, so it can hold no path character.
var albKeyIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)

// headerNamePattern is the form of a header name of the configuration.
var headerNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// regionPattern is the form of an AWS region, for example eu-west-1.
var regionPattern = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d{1,2}$`)

// claimNamePattern is the form of the name of the groups claim.
var claimNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

// JWTConfig is the configuration of the signed token.
type JWTConfig struct {
	// Preset is the known proxy, or PresetCustom.
	Preset Preset
	// Issuer is the iss claim that the JWT must have. Google IAP fills it.
	// For the AWS ALB, it is the issuer of the identity provider of the
	// load balancer.
	Issuer string
	// Audience is the aud claim that the JWT must hold. The AWS ALB sends
	// no audience: the signer takes its place.
	Audience string
	// KeyURL is the JWKS URL of a custom issuer or of Google IAP, or the
	// base of the key URL of the AWS ALB, which ends with "/". Google IAP
	// fills it, and Region fills it for the AWS ALB.
	KeyURL string
	// Region is the AWS region of the load balancer.
	Region string
	// SignerARN is the ARN of the AWS ALB. The signer field of each JWT
	// must equal it.
	SignerARN string
	// ClientID is the client ID of the authenticate rule of the AWS ALB, or
	// empty. When it is set, the client field of each JWT must equal it. One
	// load balancer can have more than one rule with the same identity
	// provider.
	ClientID string
	// GroupsClaim names the claim of the groups, or is empty for no
	// groups.
	GroupsClaim string
}

// Config is the configuration of a Method.
type Config struct {
	// HTTPClient reads the keys of the issuer. It must apply the egress
	// rules (egresshttp.ClientWith). Required.
	HTTPClient *http.Client
	// Enabled reports whether the provider is on. Nil means on.
	Enabled func(ctx context.Context) (bool, error)
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// ProviderID names the sign-in provider.
	ProviderID string
	// Mode is the mode of the provider: ModeJWT.
	Mode Mode
	// TrustedProxies are the addresses and the ranges of the proxies of
	// this provider. An empty list turns the provider off.
	TrustedProxies []netip.Prefix
	// UserHeader names the header of the JWT. A preset fills it.
	UserHeader string
	// JWT is the configuration of the signed token.
	JWT JWTConfig
	// KeyTimeout bounds one read of the keys of the issuer. Zero means
	// egress.Timeout.
	KeyTimeout time.Duration
}

// Method is the trusted header sign-in method.
type Method struct {
	enabled     func(ctx context.Context) (bool, error)
	now         func() time.Time
	keys        *keyCache
	providerID  string
	preset      Preset
	userHeader  string
	issuer      string
	audience    string
	signerARN   string
	albClient   string
	groupsClaim string
	proxies     []netip.Prefix
}

var _ session.RequestMethod = (*Method)(nil)

// New returns a Method for cfg. It returns ErrConfig for a configuration
// that is not valid.
func New(cfg Config) (*Method, error) {
	m := &Method{
		enabled: cfg.Enabled, now: cfg.Now, providerID: cfg.ProviderID,
		preset: cfg.JWT.Preset, userHeader: cfg.UserHeader, issuer: cfg.JWT.Issuer, audience: cfg.JWT.Audience,
		signerARN: cfg.JWT.SignerARN, albClient: cfg.JWT.ClientID, groupsClaim: cfg.JWT.GroupsClaim,
		proxies: slices.Clone(cfg.TrustedProxies), keys: nil,
	}

	if m.now == nil {
		m.now = time.Now
	}

	if !session.ValidProviderID(cfg.ProviderID) || session.ReservedProviderID(cfg.ProviderID) {
		return nil, fmt.Errorf("%w: the provider ID is not valid", ErrConfig)
	}

	if err := checkProxies(cfg.TrustedProxies); err != nil {
		return nil, err
	}

	// Defense in depth: the provider settings restrict the stored mode.
	// A caller can also build a method directly. Refuse any mode that
	// would read a header without a signature.
	if cfg.Mode != ModeJWT {
		return nil, fmt.Errorf("%w: the mode must be %q", ErrConfig, ModeJWT)
	}

	if err := configureJWT(m, cfg); err != nil {
		return nil, err
	}

	return m, nil
}

// Kind implements session.RequestMethod.
func (*Method) Kind() session.MethodKind {
	return session.MethodHeader
}

// Headers implements session.RequestMethod: the user header.
func (m *Method) Headers() []string {
	return []string{m.userHeader}
}

// Close closes the idle connections of the reads of the keys. A sign-in that
// still uses the method goes on.
func (m *Method) Close() {
	m.keys.client.CloseIdleConnections()
}

// Rule names the header of one provider and the proxies that can send it.
type Rule struct {
	// ProviderID names the sign-in provider.
	ProviderID string
	// Header is the name of the header.
	Header string
	// TrustedProxies are the addresses and the ranges of the proxies.
	TrustedProxies []netip.Prefix
}

// Strip removes the header of each rule from r, unless peer is a proxy of a rule
// with the same header. Two providers can read the same header from different
// proxies. It returns the ID of the provider of each rule whose header it
// removed, in the order of rules. The caller passes the TCP peer of the
// connection (PeerOf), never an address from a forwarded header, and writes the
// audit entry of a removed header.
//
// A rule whose header has a character outside ASCII does nothing: no request can
// have such a header, and the character would fold to a letter of another name.
// Defense in depth: the check of a provider refuses such a name too. This check
// stays, so that a wrong rule cannot remove or trust the header of another name.
func Strip(r *http.Request, peer netip.Addr, rules []Rule) []string {
	if r == nil {
		return nil
	}

	rules = slices.DeleteFunc(slices.Clone(rules), func(o Rule) bool { return !asciiOnly(o.Header) })
	removed := map[string]bool{}

	for i := range rules {
		name := strings.ToLower(rules[i].Header)

		trusted := slices.ContainsFunc(rules, func(o Rule) bool {
			return strings.EqualFold(o.Header, name) && contains(o.TrustedProxies, peer)
		})
		if _, done := removed[name]; !done && !trusted {
			removed[name] = removeHeader(r, name)
		}
	}

	var out []string

	for i := range rules {
		if removed[strings.ToLower(rules[i].Header)] {
			out = append(out, rules[i].ProviderID)
		}
	}

	return out
}

// asciiOnly reports whether name has no character outside ASCII.
func asciiOnly(name string) bool {
	return !strings.ContainsFunc(name, func(c rune) bool { return c > unicode.MaxASCII })
}

// removeHeader removes the header with the name want from r in each spelling of
// the name, also with an underscore for a hyphen, and reports whether it removed
// one. A proxy or a handler that reads another form of the name must not get
// the header.
func removeHeader(r *http.Request, want string) bool {
	removed := false

	for name := range r.Header {
		if strings.EqualFold(strings.ReplaceAll(name, "_", "-"), want) {
			delete(r.Header, name)

			removed = true
		}
	}

	return removed
}

// PeerOf returns the TCP peer of r. It never reads a header.
func PeerOf(r *http.Request) netip.Addr {
	return clientip.Peer(r)
}

// FactsOf returns the part of r that a method can read for the provider with the
// ID providerID: the address of the connection and the headers in names. An
// administrator selects the name of a header, so no list of the API description
// can hold it. FactsOf passes no other header, no cookie and no forwarded
// address. The time of the request is at.
func FactsOf(r *http.Request, names []string, providerID string, at time.Time) session.RequestFacts {
	headers := make(map[string][]string, len(names))

	for _, name := range names {
		if values := r.Header.Values(name); len(values) > 0 {
			headers[name] = slices.Clone(values)
		}
	}

	peer := PeerOf(r)

	return session.RequestFacts{
		ReceivedAt: at, Headers: headers, ProviderID: providerID, ClientChain: nil, Peer: peer, Client: peer,
	}
}

// FromRequest implements session.RequestMethod.
func (m *Method) FromRequest(ctx context.Context, f session.RequestFacts) (session.Assertion, error) {
	a, err := m.assertionFromRequest(ctx, f)
	if err != nil {
		var none session.Assertion

		return none, err
	}

	// Defense in depth: each step above checks its own value. This check
	// stays so that a value that a step missed never reaches the sign-in
	// service.
	if err := session.CheckAssertion(a, m.now()); err != nil {
		var none session.Assertion

		return none, fmt.Errorf("%w: %w", session.ErrMethodAnswer, err)
	}

	return a, nil
}

// assertionFromRequest runs the checks of FromRequest in their order.
func (m *Method) assertionFromRequest(ctx context.Context, f session.RequestFacts) (session.Assertion, error) {
	var none session.Assertion

	users, ok := f.Headers[m.userHeader]
	if !ok || len(users) == 0 {
		return none, session.ErrNoAssertion
	}

	if f.ProviderID != m.providerID {
		return none, fmt.Errorf("%w: the request is for another provider", session.ErrMethodInput)
	}

	if err := m.checkEnabled(ctx); err != nil {
		return none, err
	}

	// Defense in depth: the removal before the routes can keep a shared
	// header for another provider. Check this provider's TCP peer list
	// independently of that removal and of the signature. A forwarded
	// address does not identify the peer.
	if !m.trusted(f.Peer) {
		return none, fmt.Errorf("%w: the peer is not in the proxy list of the provider", session.ErrUntrustedSource)
	}

	if len(users) != 1 {
		return none, fmt.Errorf("%w: the user header comes more than once", session.ErrMethodInput)
	}

	// Layer 2: the signature and the claims of the token.
	return m.fromJWT(ctx, users[0])
}

// trusted reports whether peer is in the proxy list of the provider. An
// empty list trusts no peer.
func (m *Method) trusted(peer netip.Addr) bool { return contains(m.proxies, peer) }

// contains reports whether peer is in the list proxies. An address that is not
// valid is in no list.
func contains(proxies []netip.Prefix, peer netip.Addr) bool {
	if !peer.IsValid() {
		return false
	}

	peer = peer.Unmap().WithZone("")

	for _, p := range proxies {
		if p.Contains(peer) {
			return true
		}
	}

	return false
}

// checkEnabled returns ErrProviderDisabled for a provider that is off or
// that has no proxy.
func (m *Method) checkEnabled(ctx context.Context) error {
	// Defense in depth: the provider settings refuse an empty list.
	// A method built directly must also stay off without a proxy.
	if len(m.proxies) == 0 {
		return fmt.Errorf("%w: the proxy list of the provider is empty", session.ErrProviderDisabled)
	}

	if m.enabled == nil {
		return nil
	}

	on, err := m.enabled(ctx)
	if err != nil {
		return fmt.Errorf("%w: read the provider state: %w", session.ErrMethodUnavailable, err)
	}

	if !on {
		return session.ErrProviderDisabled
	}

	return nil
}

// fromJWT returns the Assertion of the signed token raw.
func (m *Method) fromJWT(ctx context.Context, raw string) (session.Assertion, error) {
	var none session.Assertion

	if len(raw) > trustrule.MaxTokenBytes || !printableASCII(raw) {
		return none, fmt.Errorf("%w: the token header is too long or has characters outside printable ASCII",
			session.ErrMethodInput)
	}

	var (
		tok trustrule.Token
		err error
	)

	if m.preset == PresetAWSALB {
		tok, err = m.verifyALB(ctx, raw)
	} else {
		tok, err = m.verifyJWKS(ctx, raw)
	}

	if err != nil {
		return none, err
	}

	return m.assertionOf(&tok)
}

// headerAssertion returns the Assertion of the trusted header for the
// subject sub of the provider id: no factor, no authentication time, no
// groups.
func headerAssertion(id, sub string) session.Assertion {
	return session.Assertion{
		AuthTime: time.Time{}, ProviderID: id, PrincipalID: "", Subject: sub, UserName: "", Email: "",
		Method: session.MethodHeader, Names: nil, Groups: nil, Factors: nil, EmailVerified: false,
		GroupsPresent: false, AuthTimeKnown: false,
	}
}
