package session

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Presets of a header provider, in ProviderConfig.HeaderPreset.
const (
	// HeaderPresetCustom is a proxy whose issuer publishes a JWKS URL.
	HeaderPresetCustom = "custom"
	// HeaderPresetGoogleIAP is Google Cloud Identity-Aware Proxy.
	HeaderPresetGoogleIAP = "google-iap"
	// HeaderPresetAWSALB is the AWS Application Load Balancer.
	HeaderPresetAWSALB = "aws-alb"
)

// Values that the presets fix. The adapter of the method has the same values.
const (
	googleIAPHeader = "X-Goog-Iap-Jwt-Assertion"
	googleIAPIssuer = "https://cloud.google.com/iap"
	googleIAPKeyURL = "https://www.gstatic.com/iap/verify/public_key-jwk"
	awsALBHeader    = "X-Amzn-Oidc-Data"
)

// ForgeableHeaders returns the headers to remove from each request while the
// stored provider p is damaged: the header of each preset, because the name in p
// can be damaged, and the header of p. It leaves out a name that no provider can
// have: without its reserved headers, for example Authorization, no request could
// sign in, and nobody could repair p.
func (p ProviderConfig) ForgeableHeaders() []string {
	out := []string{googleIAPHeader, awsALBHeader}
	if validHeaderName(p.HeaderName) {
		out = append(out, p.HeaderName)
	}

	return out
}

// validHeaderName reports whether a provider can read the header name. The write
// of a provider and each read of a stored provider use it.
//
// Defense in depth: the allowlist lets no standard header through, and the
// reserved names stop the headers with X- that the server, a proxy or a tool
// reads. The reserved names hold the standard headers too, and do not rely on the
// allowlist.
func validHeaderName(name string) bool {
	return headerNamePattern.MatchString(name) && !reservedHeader(name)
}

// Limits of the settings of a header provider.
const (
	maxHeaderText    = 512
	maxHeaderProxies = 64
)

// headerBindingPrefix starts the binding of a header provider, so that it is
// never the binding of another kind of provider.
const headerBindingPrefix = "header:"

// headerNamePattern is the allowlist of the name of the header, in any case: a
// name with X- that has up to 64 characters, or the header of Cloudflare Access,
// which has no X-. No header with a credential of the server, for example
// Authorization or Cookie, has such a name. The classes name both cases of each
// letter: the flag (?i) also accepts letters outside ASCII that fold to s or k.
var headerNamePattern = regexp.MustCompile(`^([Xx]-[A-Za-z0-9][A-Za-z0-9-]{0,61}|` +
	`[Cc][Ff]-[Aa][Cc][Cc][Ee][Ss][Ss]-[Jj][Ww][Tt]-[Aa][Ss][Ss][Ee][Rr][Tt][Ii][Oo][Nn])$`)

// albARNPattern is the form of the ARN of an AWS Application Load Balancer. The
// groups are the partition and the region.
var albARNPattern = regexp.MustCompile(
	`^arn:(aws[a-z-]{0,20}):elasticloadbalancing:([a-z]{2}(?:-[a-z]{1,16}){1,3}-[0-9]{1,2}):[0-9]{12}:` +
		`loadbalancer/app/[A-Za-z0-9-]{1,32}/[0-9a-f]{16}$`,
)

// reservedHeaders are the headers that the server, a proxy or a tool reads for
// another purpose, in lowercase. The server removes the header of a provider
// from a request of an unlisted peer, so one of these names would break other
// requests, for example each request with an access token.
func reservedHeaders() []string {
	return []string{
		"age", "allow", "authorization", "baggage", "connection", "cookie", "date", "dpop", "etag", "expect",
		"forwarded", "from", "host", "idempotency-key", "keep-alive", "origin", "pragma", "prefer", "range",
		"referer", "te", "traceparent", "tracestate", "trailer", "transfer-encoding", "upgrade", "user-agent",
		"via", "x-client-ip", "x-csrf-token", "x-http-method-override", "x-real-ip", "x-request-id", "x-requested-with",
	}
}

// reservedHeaderPrefixes are the starts of reserved names, in lowercase.
func reservedHeaderPrefixes() []string {
	return []string{
		"accept",
		"access-control-",
		"cache-",
		"content-",
		"dustpan-",
		"if-",
		"proxy-",
		"sec-",
		"x-b3-",
		"x-dustpan-",
		"x-forwarded-for",
		"x-forwarded-host",
		"x-forwarded-port",
		"x-forwarded-proto",
		"x-original-",
		"x-rewrite-",
		"x-github-",
		"x-gitlab-",
		"x-hub-",
		"x-pulumi-",
		"x-terraform-",
	}
}

// reservedHeader reports whether name is reserved, in any case. A name with a
// character outside ASCII is reserved too, because such a character can fold to
// a letter of a reserved name.
//
// Defense in depth: headerNamePattern refuses such a character too. This check
// does not rely on it.
func reservedHeader(name string) bool {
	if strings.ContainsFunc(name, func(r rune) bool { return r > unicode.MaxASCII }) {
		return true
	}

	name = strings.ToLower(name)

	return slices.Contains(reservedHeaders(), name) ||
		slices.ContainsFunc(reservedHeaderPrefixes(), func(p string) bool { return strings.HasPrefix(name, p) })
}

// hasHeader reports whether p has a setting of a header provider.
func (p ProviderConfig) hasHeader() bool {
	return p.HeaderPreset != "" || p.HeaderName != "" || p.HeaderIssuer != "" || p.HeaderAudience != "" ||
		p.HeaderKeyURL != "" || p.HeaderSignerARN != "" || p.HeaderClientID != "" || len(p.HeaderTrustedProxies) > 0
}

// withHeaderDefaults returns p with the values that its preset gives to the
// empty settings. The stored provider then shows each effective value.
func (p ProviderConfig) withHeaderDefaults() ProviderConfig {
	set := func(field *string, value string) {
		if *field == "" {
			*field = value
		}
	}

	set(&p.HeaderPreset, HeaderPresetCustom)

	switch p.HeaderPreset {
	case HeaderPresetGoogleIAP:
		set(&p.HeaderName, googleIAPHeader)
		set(&p.HeaderIssuer, googleIAPIssuer)
		set(&p.HeaderKeyURL, googleIAPKeyURL)
	case HeaderPresetAWSALB:
		set(&p.HeaderName, awsALBHeader)

		set(&p.HeaderKeyURL, albStandardKeyURL(p.HeaderSignerARN))
	default:
	}

	return p
}

// albStandardKeyURL returns the key URL of the load balancer arn, and "" for an
// ARN that is not valid or is not in the standard partition of AWS. Only that
// partition has this form of the key URL. For another partition, the
// administrator sets the URL.
func albStandardKeyURL(arn string) string {
	m := albARNPattern.FindStringSubmatch(arn)
	if len(m) != 3 || m[1] != "aws" {
		return ""
	}

	return "https://public-keys.auth.elb." + m[2] + ".amazonaws.com/"
}

// headerError returns ErrInvalidProvider with text. No text holds a value of the
// request, because a URL can hold a password.
func headerError(text string) error {
	return fmt.Errorf("%w: %s", ErrInvalidProvider, text)
}

// validateHeaderMode checks the settings of p, which is in ModeHeader, and
// refuses an issuer of OpenID Connect and OAuth settings.
func (p ProviderConfig) validateHeaderMode() error {
	if p.Issuer != "" || !p.OAuth.isZero() {
		return headerError(`a provider in the mode "header" has its issuer in the header settings, and no OAuth ` +
			`endpoints or claims`)
	}

	switch {
	case !validHeaderName(p.HeaderName):
		return headerError(fmt.Sprintf("the header name %.64q must start with X-, or be Cf-Access-Jwt-Assertion, "+
			"with at most 64 letters, digits and hyphens, and must not be a header that the server or a proxy reads for another "+
			"purpose", p.HeaderName))
	case !validHeaderIssuer(p.HeaderIssuer):
		return headerError("the header issuer must have 1 to 512 printable ASCII characters, with no space and " +
			"no user information")
	case !validHeaderKeyURL(p.HeaderKeyURL):
		return headerError("the key URL must be an absolute https URL with no user information, no query and no " +
			"fragment")
	}

	if err := p.validateHeaderPreset(); err != nil {
		return err
	}

	return validateHeaderProxies(p.HeaderTrustedProxies)
}

// validateHeaderPreset checks the settings that differ between the presets.
func (p ProviderConfig) validateHeaderPreset() error {
	switch p.HeaderPreset {
	case HeaderPresetCustom, HeaderPresetGoogleIAP:
		if p.HeaderSignerARN != "" || p.HeaderClientID != "" {
			return headerError("only the preset aws-alb has a signer ARN and a client ID")
		}

		if !validHeaderText(p.HeaderAudience) {
			return headerError("the audience is required, with 1 to 512 printable ASCII characters and no space")
		}

		if p.HeaderPreset == HeaderPresetGoogleIAP && (p.HeaderName != googleIAPHeader ||
			p.HeaderIssuer != googleIAPIssuer || p.HeaderKeyURL != googleIAPKeyURL) {
			return headerError("the preset google-iap has a fixed header name, issuer and key URL; leave them out")
		}

		return nil
	case HeaderPresetAWSALB:
		return p.validateHeaderALB()
	default:
		return headerError("the header preset must be custom, google-iap or aws-alb")
	}
}

// validateHeaderALB checks the settings of the preset of the AWS Application
// Load Balancer.
func (p ProviderConfig) validateHeaderALB() error {
	switch {
	case p.HeaderName != awsALBHeader:
		return headerError("the preset aws-alb has a fixed header name; leave it out")
	case !albARNPattern.MatchString(p.HeaderSignerARN):
		return headerError("the preset aws-alb needs the ARN of the Application Load Balancer as the signer ARN")
	case p.HeaderAudience != "":
		return headerError("the preset aws-alb has no audience: the signer ARN takes its place")
	case p.HeaderClientID != "" && !validHeaderText(p.HeaderClientID):
		return headerError("the client ID must have at most 512 printable ASCII characters and no space")
	case !strings.HasSuffix(p.HeaderKeyURL, "/"):
		return headerError(`the key URL of the preset aws-alb must end with "/"`)
	}

	// Defense in depth: the binding of the provider holds the key URL too. This
	// check stays so that a new provider ID cannot take its keys from another
	// host; it does not rely on the binding.
	if want := albStandardKeyURL(p.HeaderSignerARN); want != "" && p.HeaderKeyURL != want {
		return headerError("the preset aws-alb has a fixed key URL in the standard partition of AWS; leave it out")
	}

	return nil
}

// validateHeaderProxies refuses an empty list and each range that cannot be the
// address of a proxy.
func validateHeaderProxies(list []netip.Prefix) error {
	if len(list) == 0 || len(list) > maxHeaderProxies {
		return headerError("the list of the trusted proxies must have 1 to 64 addresses or CIDR ranges")
	}

	for _, p := range list {
		// An IPv4 address in the IPv6 form never matches: the server reads the
		// peer in the IPv4 form.
		if !p.IsValid() || p.Bits() == 0 || p.Masked() != p || p.Addr().Is4In6() {
			return headerError("a trusted proxy must be an IPv4 or IPv6 address, or a CIDR range with no host bits " +
				"and not /0")
		}
	}

	return nil
}

// validHeaderText reports whether s has 1 to maxHeaderText printable ASCII
// characters and no space.
func validHeaderText(s string) bool {
	return s != "" && len(s) <= maxHeaderText &&
		!strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}

// validHeaderIssuer reports whether s can be the issuer of a signed token. An
// issuer is often a URL, but some proxies send their host name. It is compared
// byte for byte. It has no "#": that byte separates the parts of the binding, so
// two different providers never have the same binding.
func validHeaderIssuer(s string) bool {
	if !validHeaderText(s) || strings.Contains(s, "#") {
		return false
	}

	u, err := url.Parse(s)
	if err != nil {
		return false
	}

	return u.User == nil
}

// validHeaderKeyURL reports whether s is an absolute https URL with a host and
// no user information, query or fragment.
func validHeaderKeyURL(s string) bool {
	return CheckIssuer(s) == nil && strings.HasPrefix(s, schemeHTTPS+"://")
}

// albKeySourceSeparator is between the ARN and the key URL in the source of the
// keys of a load balancer. Neither of them can hold it.
const albKeySourceSeparator = "#"

// headerKeySource returns what signs the tokens of p: the key URL, and before it
// the ARN of the load balancer for the preset aws-alb. Each load balancer of a
// region has the same key URL, so the URL alone does not name the signer. The
// ARN alone does not either: it is a public text in the token, and who controls
// the key URL can sign a token with it.
func (p ProviderConfig) headerKeySource() string {
	if p.HeaderPreset == HeaderPresetAWSALB {
		return p.HeaderSignerARN + albKeySourceSeparator + p.HeaderKeyURL
	}

	return p.HeaderKeyURL
}

// hasHeader reports whether p is a header provider.
func (p Provider) hasHeader() bool { return p.HeaderIssuer != "" || p.HeaderKeySource != "" }

// headerBinding returns what identifies the people of a header provider: the
// issuer and the source of its keys. Who controls the source of the keys can
// sign a token for each person, so another source is another binding.
func headerBinding(issuer, keySource string) string {
	return headerBindingPrefix + issuer + "#" + keySource
}

// validHeaderKeySource reports whether s has a form of headerKeySource.
func validHeaderKeySource(s string) bool {
	if arn, keyURL, ok := strings.Cut(s, albKeySourceSeparator); ok {
		return albARNPattern.MatchString(arn) && validHeaderKeyURL(keyURL)
	}

	return validHeaderKeyURL(s)
}

// checkHeaderBinding refuses a header provider whose issuer or source of the
// keys has a form that the server never records.
func checkHeaderBinding(p Provider) error {
	if !validHeaderIssuer(p.HeaderIssuer) || !validHeaderKeySource(p.HeaderKeySource) {
		return headerError("the issuer or the source of the keys is not valid")
	}

	return nil
}

// headerChangedError is the refusal of a header provider whose issuer or
// source of the keys is not the one that the store recorded for its ID. Its
// text is one sentence that names the provider ID, both bindings and the fix.
type headerChangedError struct {
	id, recorded, configured string
}

func (e headerChangedError) Error() string {
	return fmt.Sprintf("sign-in provider %q identifies its people with %q in the database and with %q in the "+
		"request, so set the issuer, the key URL and the signer ARN back, or use a new provider ID only if "+
		"another proxy signs the people in", e.id, e.recorded, e.configured)
}

// Unwrap returns ErrIssuerChanged.
func (headerChangedError) Unwrap() error { return ErrIssuerChanged }
