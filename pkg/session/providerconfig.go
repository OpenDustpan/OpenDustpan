package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/directoryconf"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

// Errors of the sign-in providers that the API manages.
var (
	// ErrProviderNotFound reports a provider ID with no stored provider.
	ErrProviderNotFound = errors.New("sign-in provider not found")
	// ErrProviderExists reports a provider ID that is already in use.
	ErrProviderExists = errors.New("sign-in provider already exists")
	// ErrProviderChanged reports a change of a provider whose stored
	// version is not the version that the change read.
	ErrProviderChanged = errors.New("sign-in provider changed since it was read")
	// ErrProviderInUse reports a delete of a provider ID that a principal
	// has in its subject.
	ErrProviderInUse = errors.New("sign-in provider has principals")
	// ErrInvalidProvider reports a provider that fails validation.
	ErrInvalidProvider = errors.New("invalid sign-in provider")
	// ErrProviderDisabled reports a stored provider that is disabled.
	ErrProviderDisabled = errors.New("sign-in provider is disabled")
)

// Limits of a stored provider.
const (
	maxDisplayName  = 64
	maxClientID     = 256
	maxIssuer       = 512
	maxScopes       = 16
	maxScope        = 64
	maxSealedSecret = 4096
)

// providerIDPattern is the form of a provider ID: a lowercase letter, then
// up to 31 lowercase letters, digits and hyphens.
var providerIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidProviderID reports whether id has the form of a provider ID.
func ValidProviderID(id string) bool {
	return providerIDPattern.MatchString(id)
}

// DevProviderID is the provider ID that the dev sign-in of opendustpan dev
// uses for its sessions. No configured or stored provider can have it, so a
// provider cannot compose the subject of the dev person ("dev:admin").
const DevProviderID = "dev"

// LocalProviderID is the provider ID that the password sign-in of a local
// user records. No identity provider can take it.
const LocalProviderID = "local"

// ReservedProviderID reports whether no identity provider can have id. The
// subject of a person starts with the provider ID and a colon, and the server
// uses these prefixes for its own subjects: the dev person, the housekeeping
// principals, an identity provider and a SCIM token that remove members, the
// local users, the service principals of a namespace, a sign-in with no person
// ("sign-in:<provider ID>"), the system and a refused access token. A provider
// with such an ID could name one of them in the audit log.
func ReservedProviderID(id string) bool {
	switch id {
	case DevProviderID, LocalProviderID, "housekeeping", "identity-provider", "namespace-principal",
		"scim-token", "sign-in", "system", "token":
		return true
	default:
		return false
	}
}

// SubjectPrefix returns the prefix of the subject of each person who signs
// in with the provider id: the subject is "<provider ID>:<sub>".
func SubjectPrefix(id string) string {
	return id + ":"
}

// ProviderConfig is a sign-in provider that the API manages. SealedSecret
// is the client secret, sealed in the installation scope of the provider,
// never the secret itself. Version counts the changes of the provider. A
// provider that is not Enabled refuses each sign-in. A provider in
// ModeOIDC has an Issuer and empty OAuth settings; a provider in ModeOAuth
// has OAuth settings and an empty Issuer. A provider in ModeCAS has the
// two CAS fields, and no client ID, no client secret and no scopes.
// CASServerURL is the base URL of the CAS server, with https.
// CASSubjectAttribute names the attribute of the answer of the CAS server that
// identifies a person. The CAS user is never the subject, because a CAS server
// can give a user name to another person, who would then sign in as the first
// one. Both CAS fields are empty in each other mode.
//
// A provider in ModeHeader has the Header fields, and no client secret and no
// scopes. A proxy sends a signed token in the header HeaderName, and only a
// peer of HeaderTrustedProxies can send it. HeaderIssuer and HeaderAudience are
// the claims that the token must have, and HeaderKeyURL gives the keys. For
// the preset HeaderPresetAWSALB, HeaderSignerARN takes the place of the
// audience, and HeaderClientID is optional. The Header fields are empty in each
// other mode.
// A provider in ModeLDAP has only Directory and no client or scopes.
type ProviderConfig struct {
	Directory            json.RawMessage
	CreatedAt            time.Time
	UpdatedAt            time.Time
	ID                   string
	Mode                 ProviderMode
	Issuer               string
	DisplayName          string
	ClientID             string
	SealedSecret         []byte
	Scopes               []string
	OAuth                OAuthSettings
	CASServerURL         string
	CASSubjectAttribute  string
	HeaderPreset         string
	HeaderName           string
	HeaderIssuer         string
	HeaderAudience       string
	HeaderKeyURL         string
	HeaderSignerARN      string
	HeaderClientID       string
	HeaderTrustedProxies []netip.Prefix
	// Unreadable names the settings of a stored provider that the store cannot
	// decode, from SettingScopes, SettingDirectory and SettingTrustedProxies.
	// An unreadable list or directory is empty here. No store keeps this field.
	// Validate refuses the provider until a change sets each unreadable setting.
	Unreadable []string
	Version    int64
	AutoCreate bool
	Enabled    bool
}

// Names of the settings in ProviderConfig.Unreadable. They are the names in the API.
const (
	SettingScopes         = "scopes"
	SettingDirectory      = "ldap"
	SettingTrustedProxies = "header.trustedProxies"
)

// CanSignIn reports whether a person can start a sign-in through the stored
// provider p: p is enabled and not damaged. A damaged provider is one that
// Validate refuses. A change or a restore outside the API, or an older version,
// can leave one.
func (p ProviderConfig) CanSignIn() bool {
	return p.Enabled && p.Validate() == nil
}

// Binding returns what identifies the people of p, for BindProviders.
func (p ProviderConfig) Binding() Provider {
	out := Provider{
		ID:           p.ID,
		Issuer:       "",
		UserinfoURL:  "",
		DirectoryURL: "", DirectorySubject: "",
		CASServerURL:        "",
		CASSubjectAttribute: "",
		HeaderIssuer:        "",
		HeaderKeySource:     "",
	}

	if p.Mode == ModeLDAP && p.Directory != nil {
		if s, err := directoryconf.Parse(p.Directory); err == nil {
			out.DirectoryURL, out.DirectorySubject = s.URL, s.Subject
		}

		return out
	}

	if p.Mode == ModeOAuth {
		out.UserinfoURL = p.OAuth.UserinfoURL

		return out
	}

	if p.Mode == ModeCAS {
		out.CASServerURL, out.CASSubjectAttribute = p.CASServerURL, p.CASSubjectAttribute

		return out
	}

	if p.Mode == ModeHeader {
		out.HeaderIssuer, out.HeaderKeySource = p.HeaderIssuer, p.headerKeySource()

		return out
	}

	out.Issuer = p.Issuer

	return out
}

// NeedsReach reports whether the change of the provider from old to p can
// change who signs in, as which person or with which groups. Each field counts,
// except the harmless ones that guarded names.
func (p ProviderConfig) NeedsReach(old ProviderConfig) bool {
	if p.Enabled && !old.Enabled || p.AutoCreate && !old.AutoCreate {
		return true
	}

	changed, before := p, old

	// Compare valid LDAP settings by the fields that affect sign-in. Keep the
	// raw comparison for unreadable settings so that repairs still need reach.
	if changed.Mode == ModeLDAP && before.Mode == ModeLDAP {
		oldSettings, oldErr := directoryconf.Parse(before.Directory)
		newSettings, err := directoryconf.Parse(changed.Directory)
		if oldErr == nil && err == nil && oldSettings.SameTrust(newSettings) {
			changed.Directory, before.Directory = nil, nil
		}
	}

	return !reflect.DeepEqual(changed.guarded(), before.guarded())
}

// SettingsRefused reports whether p is an LDAP provider whose settings this
// version of the server cannot read, for example a row of another version or of a
// restored backup. Such a provider signs nobody in, and is no sign-in path. A
// disable and a delete of it work.
func (p ProviderConfig) SettingsRefused() bool {
	if p.Mode != ModeLDAP {
		return false
	}

	_, err := directoryconf.Parse(p.Directory)

	return err != nil
}

// Validate returns ErrInvalidProvider for a provider that a store must
// not keep.
func (p ProviderConfig) Validate() error {
	if len(p.Unreadable) > 0 {
		return fmt.Errorf("%w: the server cannot read the stored value of %s: set it again, or delete the provider",
			ErrInvalidProvider, strings.Join(p.Unreadable, ", "))
	}

	if err := p.validateNames(); err != nil {
		return err
	}

	if err := p.validateClient(); err != nil {
		return err
	}

	switch {
	case p.Version < 1:
		return fmt.Errorf("%w: the version must be 1 or more", ErrInvalidProvider)
	case p.CreatedAt.IsZero() || p.UpdatedAt.Before(p.CreatedAt):
		return fmt.Errorf("%w: the provider needs a creation time no later than its update time", ErrInvalidProvider)
	default:
		return validScopes(p.Scopes)
	}
}

// guarded returns p without the fields whose change cannot let another person
// in: the times, the version, the display name of the provider and the claims
// that only give the display name of a person. NeedsReach compares Enabled and
// AutoCreate on its own, because only a change to true lets a person in. A new
// field is guarded until it has a line here.
func (p ProviderConfig) guarded() ProviderConfig {
	p.CreatedAt, p.UpdatedAt, p.Version, p.DisplayName = time.Time{}, time.Time{}, 0, ""
	p.OAuth.NameClaim, p.OAuth.UsernameClaim, p.OAuth.EmailClaim = "", "", ""
	p.Enabled, p.AutoCreate = false, false

	// A store can read an empty list as nil. The order of the scopes has no
	// meaning, but a new order counts: the check is only an extra step then.
	if len(p.Scopes) == 0 {
		p.Scopes = nil
	}

	if len(p.HeaderTrustedProxies) == 0 {
		p.HeaderTrustedProxies = nil
	}

	// A mode with no client has no secret.
	if len(p.SealedSecret) == 0 {
		p.SealedSecret = nil
	}

	return p
}

// validateClient checks the client ID and the sealed client secret of p. A
// mode with no client at the identity provider must have neither, and no
// scopes, so that no stored value looks as if it had an effect.
func (p ProviderConfig) validateClient() error {
	if !p.Mode.hasClient() {
		if p.ClientID != "" || len(p.SealedSecret) > 0 || len(p.Scopes) > 0 {
			return fmt.Errorf("%w: a provider in the mode %q has no client ID, no client secret and no scopes",
				ErrInvalidProvider, p.Mode)
		}

		return nil
	}

	switch {
	case p.ClientID == "" || len(p.ClientID) > maxClientID || hasControl(p.ClientID):
		return fmt.Errorf("%w: the client ID must have 1 to %d bytes and no control character",
			ErrInvalidProvider, maxClientID)
	case len(p.SealedSecret) == 0 || len(p.SealedSecret) > maxSealedSecret:
		return fmt.Errorf("%w: the sealed client secret must have 1 to %d bytes", ErrInvalidProvider, maxSealedSecret)
	default:
		return nil
	}
}

// validateNames checks the ID, the mode with its settings, and the display
// name of p.
func (p ProviderConfig) validateNames() error {
	if !ValidProviderID(p.ID) {
		return fmt.Errorf("%w: the provider ID %q does not match %s", ErrInvalidProvider, p.ID, providerIDPattern)
	}

	if ReservedProviderID(p.ID) {
		return fmt.Errorf("%w: the provider ID %q is reserved: use another ID", ErrInvalidProvider, p.ID)
	}

	if err := p.validateMode(); err != nil {
		return err
	}

	if p.DisplayName == "" || len(p.DisplayName) > maxDisplayName || hasControl(p.DisplayName) {
		return fmt.Errorf("%w: the display name must have 1 to %d bytes and no control character",
			ErrInvalidProvider, maxDisplayName)
	}

	return nil
}

// validateNoOtherMode refuses the CAS settings and the header settings of a
// provider in another mode.
func (p ProviderConfig) validateNoOtherMode() error {
	if p.Mode != ModeCAS {
		if err := p.validateNoCAS(); err != nil {
			return err
		}
	}

	if p.Mode != ModeHeader && p.hasHeader() {
		return fmt.Errorf("%w: only a provider in the mode %q has header settings", ErrInvalidProvider, ModeHeader)
	}

	return nil
}

// validateOIDCMode checks the issuer of an OpenID Connect provider, and that it
// has no OAuth endpoint or claim.
func (p ProviderConfig) validateOIDCMode() error {
	if !p.OAuth.isZero() {
		return fmt.Errorf(
			"%w: a provider in the mode %q has no OAuth endpoints or claims",
			ErrInvalidProvider,
			ModeOIDC,
		)
	}

	if err := CheckIssuer(p.Issuer); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidProvider, err)
	}

	return nil
}

// validateMode checks the mode of p and the issuer, the OAuth settings, the CAS
// settings or the header settings that the mode needs. It refuses the settings of another mode.
func (p ProviderConfig) validateMode() error {
	if err := p.validateNoOtherMode(); err != nil {
		return err
	}

	if p.Mode != ModeLDAP && p.Directory != nil {
		return fmt.Errorf(
			"%w: only a provider in the mode %q has the settings of a directory",
			ErrInvalidProvider,
			ModeLDAP,
		)
	}

	switch p.Mode {
	case ModeOIDC:
		return p.validateOIDCMode()
	case ModeOAuth:
		if p.Issuer != "" {
			return fmt.Errorf("%w: a provider in the mode %q has no issuer", ErrInvalidProvider, ModeOAuth)
		}

		return p.OAuth.validate()
	case ModeCAS:
		return p.validateCASMode()
	case ModeHeader:
		return p.validateHeaderMode()
	case ModeLDAP:
		return p.validateDirectory()
	case ModeSAML:
		// Fail closed: the mode has no settings and no method yet, so a
		// stored provider of the mode could sign no person in.
		return fmt.Errorf(
			"%w: the mode %q has no sign-in method in this version; the mode must be %q, %q, %q, %q or %q",
			ErrInvalidProvider,
			p.Mode,
			ModeOIDC,
			ModeOAuth,
			ModeCAS,
			ModeHeader,
			ModeLDAP,
		)
	default:
		return fmt.Errorf("%w: the mode must be %q, %q, %q, %q or %q", ErrInvalidProvider, ModeOIDC, ModeOAuth,
			ModeCAS, ModeHeader, ModeLDAP)
	}
}

// validateDirectory checks a provider in ModeLDAP. It has the settings of its
// directory and nothing of another mode.
func (p ProviderConfig) validateDirectory() error {
	switch {
	case p.Directory == nil:
		return fmt.Errorf(
			"%w: a provider in the mode %q needs the settings of its directory",
			ErrInvalidProvider,
			ModeLDAP,
		)
	case p.Issuer != "" || !p.OAuth.isZero() || p.ClientID != "" || len(p.SealedSecret) != 0 || len(p.Scopes) != 0:
		return fmt.Errorf("%w: a provider in the mode %q has no issuer, endpoint, client, secret or scope",
			ErrInvalidProvider, ModeLDAP)
	default:
		s, err := directoryconf.Parse(p.Directory)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidProvider, err)
		}

		return validateDirectorySettings(s)
	}
}

// ErrIssuer reports an OpenID Connect issuer URL that the server refuses.
// Its text never holds the issuer, because the issuer can hold a password.
var ErrIssuer = errors.New("the issuer must be an absolute https URL, or http on a loopback host, with a host " +
	"and with no user information, no query and no fragment, so set the issuer to that form")

// CheckIssuer returns an error that matches ErrIssuer for an issuer that is
// not an absolute URL of this form: the scheme is exactly "https", or exactly
// "http" with a loopback host; the host is a list of ASCII letter, digit and
// hyphen labels with no trailing dot, or an IP address in the form of a
// literal; the port, if present, is from 1 to 65535; each path segment has
// only the characters of a URL path segment, and no segment is "." or "..".
// It refuses user information, a query, a fragment, a space, a control
// character, a byte of 0x7f or more and a text of more than 512 bytes. It does
// not change the issuer to make it valid.
func CheckIssuer(issuer string) error {
	if issuer == "" || len(issuer) > maxIssuer || !issuerBytesAllowed(issuer) {
		return ErrIssuer
	}

	parts, ok := splitIssuer(issuer)
	if !ok {
		return ErrIssuer
	}

	host, ok := issuerHost(parts.authority)
	if !ok || !issuerSchemeAllowed(parts.scheme, host) || !issuerPathAllowed(parts.path) {
		return ErrIssuer
	}

	return nil
}

// issuerParts are the three parts of an issuer.
type issuerParts struct {
	scheme, authority, path string
}

// splitIssuer splits an issuer into its scheme, its authority and its path.
// The path is empty, or starts with "/". It returns false when the scheme is
// not exactly "https" or "http".
func splitIssuer(issuer string) (issuerParts, bool) {
	scheme, rest, found := strings.Cut(issuer, "://")
	if !found || (scheme != schemeHTTPS && scheme != schemeHTTP) {
		return issuerParts{scheme: "", authority: "", path: ""}, false
	}

	authority, path, _ := strings.Cut(rest, "/")
	if path != "" || strings.HasSuffix(rest, "/") {
		path = "/" + path
	}

	return issuerParts{scheme: scheme, authority: authority, path: path}, true
}

// issuerSchemeAllowed reports whether the scheme is "https", or "http" with
// a loopback host.
func issuerSchemeAllowed(scheme, host string) bool {
	return scheme == schemeHTTPS || (scheme == schemeHTTP && LoopbackHost(host))
}

// issuerBytesAllowed reports whether each byte of s is a printable ASCII
// character that is not a space, a back slash, a query mark or a fragment mark.
//
// Defense in depth: the host and the path checks refuse these bytes too. This
// check stays so that a change of those checks cannot let a control or a
// non-ASCII character through. It does not rely on them.
func issuerBytesAllowed(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c <= 0x20 || c >= 0x7f || c == '\\' || c == '?' || c == '#' {
			return false
		}
	}

	return true
}

// issuerHost checks the authority of an issuer and returns its host with no
// brackets. It refuses user information, an empty host and a port that is not
// from 1 to 65535.
func issuerHost(authority string) (string, bool) {
	// Defense in depth: issuerDomain and issuerPort refuse "@" too, because
	// it is not a label character and not a digit. This check stays so that
	// a change of those two cannot let user information through. It does not
	// rely on them.
	if authority == "" || strings.Contains(authority, "@") {
		return "", false
	}

	if strings.HasPrefix(authority, "[") {
		return issuerIPLiteral(authority)
	}

	host := authority

	if h, port, found := strings.CutLast(authority, ":"); found {
		if !issuerPort(port) {
			return "", false
		}

		host = h
	}

	if !issuerDomain(host) {
		return "", false
	}

	return host, true
}

// issuerIPLiteral checks an authority that starts with "[": an IP address
// with no zone, in brackets, and an optional port.
func issuerIPLiteral(authority string) (string, bool) {
	end := strings.Index(authority, "]")
	if end < 0 {
		return "", false
	}

	host, port := authority[1:end], authority[end+1:]

	a, err := netip.ParseAddr(host)
	if err != nil || a.Zone() != "" {
		return "", false
	}

	if port != "" && (port[0] != ':' || !issuerPort(port[1:])) {
		return "", false
	}

	return host, true
}

// maxPortDigits is the number of digits of the largest port, 65535.
const maxPortDigits = 5

// maxPort is the largest port.
const maxPort = 65535

// issuerPort reports whether p is a port from 1 to 65535 in decimal digits.
func issuerPort(p string) bool {
	if p == "" || len(p) > maxPortDigits {
		return false
	}

	for i := range len(p) {
		if p[i] < '0' || p[i] > '9' {
			return false
		}
	}

	n, err := strconv.Atoi(p)

	return err == nil && n >= 1 && n <= maxPort
}

// maxHostBytes and maxLabelBytes are the limits of a DNS name.
const (
	maxHostBytes  = 253
	maxLabelBytes = 63
)

// issuerDomain reports whether host is an IPv4 address, or a list of ASCII
// letter, digit and hyphen labels with no trailing dot. A host of only digits
// and dots must be an IPv4 address.
func issuerDomain(host string) bool {
	if host == "" || len(host) > maxHostBytes {
		return false
	}

	if strings.Trim(host, "0123456789.") == "" {
		a, err := netip.ParseAddr(host)

		return err == nil && a.Is4()
	}

	for label := range strings.SplitSeq(host, ".") {
		if !issuerLabel(label) {
			return false
		}
	}

	return true
}

// issuerLabel reports whether label is 1 to 63 ASCII letters, digits and
// hyphens, with no hyphen at its start or its end.
func issuerLabel(label string) bool {
	if label == "" || len(label) > maxLabelBytes || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}

	for i := range len(label) {
		if !isLabelByte(label[i]) {
			return false
		}
	}

	return true
}

// isLabelByte reports whether c is an ASCII letter, digit or hyphen.
func isLabelByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-'
}

// issuerPathAllowed reports whether each segment of path has only the
// characters of a URL path segment, with a percent sign only before two hex
// digits, and is not "." or ".." in plain or in percent-encoded form.
func issuerPathAllowed(path string) bool {
	if path == "" {
		return true
	}

	for seg := range strings.SplitSeq(path[1:], "/") {
		if !issuerSegmentAllowed(seg) {
			return false
		}

		dec, err := url.PathUnescape(seg)
		if err != nil || dec == "." || dec == ".." {
			return false
		}
	}

	return true
}

// issuerSegmentAllowed reports whether seg has only unreserved characters,
// sub-delimiters, colon, at sign and well-formed percent escapes.
func issuerSegmentAllowed(seg string) bool {
	for i := 0; i < len(seg); i++ {
		c := seg[i]

		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("-._~!$&'()*+,;=:@", c) >= 0:
		case c == '%' && i+2 < len(seg) && isHex(seg[i+1]) && isHex(seg[i+2]):
			i += 2
		default:
			return false
		}
	}

	return true
}

// isHex reports whether c is a hexadecimal digit.
func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// LoopbackHost reports whether host is localhost or a loopback IP address.
func LoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

// validScopes refuses more than maxScopes scopes, an empty scope, a scope
// over maxScope bytes, and a scope with a space or a control character.
func validScopes(scopes []string) error {
	if len(scopes) > maxScopes {
		return fmt.Errorf("%w: at most %d scopes", ErrInvalidProvider, maxScopes)
	}

	for _, s := range scopes {
		if s == "" || len(s) > maxScope || strings.ContainsAny(s, " ") || hasControl(s) {
			return fmt.Errorf("%w: each scope must have 1 to %d bytes and no space", ErrInvalidProvider, maxScope)
		}
	}

	return nil
}

// hasControl reports whether s has a control character.
func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// ProviderConfigStore keeps the sign-in providers that the API manages.
// Each change appends its audit entry e in the scope @server in the same
// transaction, so the change and its entry commit together or not at all.
type ProviderConfigStore interface {
	// CreateProviderConfig stores p, and binds its ID to p.Binding() with
	// BindProviders in the same transaction, so a refused create binds nothing.
	// It returns ErrProviderExists when the ID is in use, ErrIssuerChanged when
	// the ID has another binding, and ErrInvalidProvider for a provider that
	// fails Validate. If the ID has no binding and people already signed
	// in with its prefix, it returns ErrProviderHasPeople. An administrator
	// can also make accounts before the first sign-in. The provider decides
	// who signs in as them. So the same transaction runs reach before
	// the write, with its reads r and with each principal and each group that
	// gives the people of the ID their reach. An error of reach refuses the
	// create. A nil reach refuses it with an error that matches
	// identity.ErrDenied.
	// An enabled provider can turn off password sign-in. A create that
	// removes the last administrator sign-in returns access.ErrLastSiteAdministrator
	// with no change and no binding.
	CreateProviderConfig(
		ctx context.Context, p ProviderConfig, e audit.Entry,
		reach func(ctx context.Context, r principal.GroupReads, principals, groups []string) error,
	) error
	// GetProviderConfig returns the provider id, or ErrProviderNotFound. A list
	// of the provider that the store cannot decode is empty and is in
	// Unreadable: it is no error, so that one damaged row does not stop the
	// others and an administrator can repair or delete it.
	GetProviderConfig(ctx context.Context, id string) (ProviderConfig, error)
	// ListProviderConfigs returns every stored provider, ordered by ID. It
	// returns an empty list when the store holds none. It treats a list that it
	// cannot decode as GetProviderConfig does.
	ListProviderConfigs(ctx context.Context) ([]ProviderConfig, error)
	// UpdateProviderConfig replaces the provider p.ID with p when its
	// stored version is p.Version-1, and binds the ID as CreateProviderConfig
	// does. It returns ErrProviderNotFound for an unknown ID,
	// ErrProviderChanged for another stored version, ErrIssuerChanged when the
	// ID has another binding, and ErrInvalidProvider for a provider that fails
	// Validate. The creation
	// time stays. When p is disabled, the same write ends every active
	// session of a principal whose subject starts with SubjectPrefix(p.ID),
	// at e.At with ReasonEnded, and writes e through WithSessionsEnded. When
	// p is disabled, the same transaction also applies path after the write
	// and returns localuser.ErrNoSignInPath or
	// localuser.ErrSignInPathUnavailable, with no change, when path refuses.
	// It returns access.ErrLastSiteAdministrator, with no change, when no site
	// administrator could sign in after the update.
	// It also returns an error that matches localuser.ErrNoSignInPath when the
	// update takes the last provider that can sign a person in (CanSignIn) while
	// an enabled one with damage stays and the configuration has no provider.
	// When p.NeedsReach is true for the stored provider, the same transaction
	// runs reach before the write, as CreateProviderConfig does.
	UpdateProviderConfig(
		ctx context.Context, p ProviderConfig, e audit.Entry, guard setting.Guard,
		reach func(ctx context.Context, r principal.GroupReads, principals, groups []string) error,
	) error
	// DisableProviderConfig sets the provider p.ID to disabled when its stored
	// version is p.Version-1, and sets the version to p.Version and the update
	// time to p.UpdatedAt. Nothing else of the provider changes, and the other
	// fields of p are not read. In the same write it ends every active session
	// of a principal whose subject starts with SubjectPrefix(p.ID), at e.At
	// with ReasonEnded, and writes e through WithSessionsEnded. It only narrows
	// access, so it runs in maintenance mode, and UpdateProviderConfig, which
	// can enable a provider and change its issuer and client, does not. It
	// returns ErrProviderNotFound for an unknown ID and ErrProviderChanged for
	// another stored version. The same transaction applies guard after the
	// write and returns its refusal, with no change; a nil guard applies the
	// strictest rule of the store. It also returns an error that matches
	// localuser.ErrNoSignInPath, with no change, when the disable takes the last
	// provider that can sign a person in while an enabled one with damage stays,
	// as UpdateProviderConfig does. It returns access.ErrLastSiteAdministrator,
	// with no change, when no site administrator could sign in after the
	// disable. The last two rules let the disable pass when e.Subject is a
	// temporary administrator that did not end at e.At and e.TokenID is a live
	// access token of the same person. When no site administrator can sign in
	// then, the entry gets the reason ReasonNoAdministratorLeft and the method
	// returns true. In each other case it returns false.
	DisableProviderConfig(ctx context.Context, p ProviderConfig, e audit.Entry, guard setting.Guard) (bool, error)
	// DeleteProviderConfig deletes the provider id. It returns
	// ErrProviderNotFound for an unknown ID, and ErrProviderInUse while a
	// principal, also a deleted one, has a subject that starts with
	// SubjectPrefix(id). The same transaction applies path after the delete
	// and returns localuser.ErrNoSignInPath or
	// localuser.ErrSignInPathUnavailable, with no change, when path refuses. It
	// refuses a delete that leaves only damaged providers enabled as
	// UpdateProviderConfig does.
	DeleteProviderConfig(ctx context.Context, id string, e audit.Entry, guard setting.Guard) error
}

// ProviderSessionStore creates the sessions of the stored providers.
type ProviderSessionStore interface {
	// CheckStoredProvider compares used, the provider that a sign-in read, with
	// the stored provider and its record of now. It returns ErrProviderNotFound
	// when the provider is gone, and else the errors of ProviderConfig.CheckCurrent. A
	// sign-in calls it before it reaches a person. It works in maintenance mode.
	CheckStoredProvider(ctx context.Context, used *ProviderConfig) error
	// CreateProviderSession is Store.CreateSession for a session of the
	// stored provider s.Provider, which the sign-in read as used. In the same
	// transaction, before the insert, it does CheckStoredProvider with a shared
	// lock on the provider. So a disable, a change or a rebind that commits first
	// refuses the session, and a disable or a rebind that commits later ends it. It
	// returns the errors of CheckStoredProvider, and ErrInvalidProvider when used is
	// another provider than s.Provider, and then changes nothing. Else it returns
	// the errors of Store.CreateSession.
	CreateProviderSession(
		ctx context.Context,
		s Session,
		used *ProviderConfig,
		d Digest,
		e audit.Entry,
	) (Session, error)
}

// ReasonNoAdministratorLeft is the reason of the audit entry of a disable after
// which no site administrator whose role has no end can sign in. Only a
// temporary administrator can make such a disable.
const ReasonNoAdministratorLeft = "sign-in-provider.no-administrator-left"

// ChangeSessionsEnded is the key of the audit change that counts the
// sessions that the disable of a sign-in provider ended.
const ChangeSessionsEnded = "sessionsEnded"

// WithSessionsEnded returns e with the change ChangeSessionsEnded when n
// sessions ended, and e as it is when n is 0. A store calls it inside the
// write that ends the sessions, so the entry holds the count of that write.
func WithSessionsEnded(e audit.Entry, n int64) audit.Entry {
	if n == 0 {
		return e
	}

	e.Changes = append(slices.Clone(e.Changes), audit.Change{
		Key: ChangeSessionsEnded, Old: nil, New: strconv.FormatInt(n, 10), Layer: "", TakesEffect: "",
	})

	return e
}
