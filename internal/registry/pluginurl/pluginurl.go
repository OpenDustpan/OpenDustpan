// Package pluginurl signs and verifies the download URL of a private Pulumi
// plugin. The Pulumi CLI downloads a plugin from the URL that the registry
// lookup gives, with no credential, and appends the archive name to its path.
// So the URL carries a short-lived token in a path segment.
//
// The token is "pu1.<key ID>.<payload>.<mac>". The key ID names the session
// key version whose purpose key "opendustpan plugin-download-url v1" made the
// MAC. The payload and the MAC are base64url with no padding. The payload is
// signed, not encrypted: it holds no secret.
package pluginurl

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/session"
)

const (
	// Validity is how long a signed plugin URL stays valid after its issue.
	Validity = 300 * time.Second
	// ClockSkew is the difference between the clocks of two instances that a
	// verify accepts: the expiry may be up to Validity plus ClockSkew after
	// the time of the verifying instance.
	ClockSkew = 60 * time.Second
	// MaxTokenBytes is the longest token that Verify reads. It holds the
	// longest claims: a subject of 255 bytes, and a principal ID, a namespace, a
	// plugin and a version of 64 bytes each.
	MaxTokenBytes = 1024
	// prefix starts each token. It names the purpose and the format. A sealed
	// value of the session key ring starts with "v1.", so the two never parse
	// as each other.
	prefix = "pu1"
	// macTextLength is the length of the base64url text of a MAC of 32 bytes
	// with no padding.
	macTextLength = 43
	// issuanceBytes is the length of the random ID of one issue.
	issuanceBytes = 16
	// decimal is the base of the numbers of a payload.
	decimal = 10
	// netstringFrame is the most bytes that a netstring adds to a field.
	netstringFrame = 21
	// maxPartBytes bounds one field of a payload.
	maxPartBytes = 256
	// archivePrefix and archiveSuffix frame the archive name that the Pulumi
	// CLI appends: pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz.
	archivePrefix = "pulumi-resource-"
	archiveSuffix = ".tar.gz"
)

// ErrSignatureInvalid reports a token that does not verify. Each reason
// sentinel wraps it.
var ErrSignatureInvalid = errors.New("the plugin download URL is not valid")

// Reason sentinels of a refused verify. Each wraps ErrSignatureInvalid. The
// audit entry of a refusal names the reason.
var (
	// ErrURLMalformed reports a token or a file name outside its form.
	ErrURLMalformed = fmt.Errorf("%w: malformed", ErrSignatureInvalid)
	// ErrURLKeyUnknown reports a key ID that the ring does not hold, or holds
	// as retired.
	ErrURLKeyUnknown = fmt.Errorf("%w: key unknown or retired", ErrSignatureInvalid)
	// ErrURLMAC reports a MAC that does not verify.
	ErrURLMAC = fmt.Errorf("%w: MAC does not verify", ErrSignatureInvalid)
	// ErrURLExpired reports an expiry in the past or too far in the future.
	ErrURLExpired = fmt.Errorf("%w: expired", ErrSignatureInvalid)
	// ErrURLFileMismatch reports an archive name that the token does not name.
	ErrURLFileMismatch = fmt.Errorf("%w: file name does not match", ErrSignatureInvalid)
)

var (
	// ErrInvalid reports claims outside their allowlists, or a signer that
	// cannot start.
	ErrInvalid = errors.New("the plugin URL claims are not valid")
	// ErrUnavailable reports a session key ring that cannot give a key now: a
	// stale ring, or no version that seals. A URL can be valid, and the
	// instance cannot tell, so the caller answers 503 and never 403.
	ErrUnavailable = errors.New("the session key ring cannot give a key now")
)

var (
	// platformPartRE is the allowlist of the OS and the arch of an archive
	// name.
	platformPartRE = regexp.MustCompile(`^[a-z0-9]{1,32}$`)
	// base64URLRE is the allowlist of a base64url part with no padding.
	base64URLRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	// issuanceRE is the form of an issuance ID.
	issuanceRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
	// subjectRE is the allowlist of the subject of an issuer: the form of the
	// subject of each principal record, which includes a SPIFFE ID.
	subjectRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+:/-]{0,254}$`)
	// kindRE is the allowlist of the kind of an issuer.
	kindRE = regexp.MustCompile(`^[a-z]{0,32}$`)
	// principalIDRE is the allowlist of the ID of the principal record of an
	// issuer. It is empty for a bootstrap administrator.
	principalIDRE = regexp.MustCompile(`^(?:[A-Za-z0-9][A-Za-z0-9._-]{0,63})?$`)
)

// Issuer is the principal that asked for a URL. The download authorizes it
// again. PrincipalID is the stable ID of its principal record: another person
// can get the subject after the record is deleted, and never the ID. It is
// empty for a bootstrap administrator only, which has no record.
type Issuer struct {
	PrincipalID string
	Subject     string
	Kind        identity.Kind
	Admin       bool
}

// Claims names what a URL lets its holder download: one version of one plugin
// of one namespace, on each platform. Only NewClaims makes valid claims.
type Claims struct {
	namespaceID namespace.ID
	namespace   namespace.Name
	plugin      string
	version     string
	issuer      Issuer
}

// NewClaims returns the claims of a URL, or ErrInvalid for a field outside
// its allowlist.
func NewClaims(id namespace.ID, ns namespace.Name, plugin, version string, issuer Issuer) (Claims, error) {
	c := Claims{namespaceID: id, namespace: ns, plugin: plugin, version: version, issuer: issuer}
	if err := c.check(); err != nil {
		return Claims{}, err
	}

	return c, nil
}

// check reports whether each field of c is in its allowlist.
func (c Claims) check() error {
	addr := registry.Address{Namespace: c.namespace, Kind: registry.KindPlugin, Name: c.plugin, System: ""}

	switch {
	case func() bool { _, err := namespace.ParseID(c.namespaceID.String()); return err != nil }():
		return fmt.Errorf("%w: namespace ID", ErrInvalid)
	case addr.Validate() != nil:
		return fmt.Errorf("%w: namespace or plugin", ErrInvalid)
	case registry.ValidateVersion(c.version) != nil || len(c.version) > maxPartBytes:
		return fmt.Errorf("%w: version", ErrInvalid)
	case !subjectRE.MatchString(c.issuer.Subject) || !kindRE.MatchString(string(c.issuer.Kind)) ||
		!principalIDRE.MatchString(c.issuer.PrincipalID) || (c.issuer.PrincipalID == "" && !c.issuer.Admin):
		return fmt.Errorf("%w: issuer", ErrInvalid)
	}

	return nil
}

// URL is a signed plugin URL: the token of its path and its expiry.
type URL struct {
	Token      string
	KeyID      string
	IssuanceID string
	ExpiresAt  time.Time
}

// Platform is the OS and the arch of an archive name.
type Platform struct {
	OS   string
	Arch string
}

// Verified is a token that Verify checked. It has unexported fields and no
// exported constructor, so a download can stream only a verified token.
type Verified struct {
	claims     Claims
	keyID      string
	issuanceID string
	expiresAt  time.Time
	platform   Platform
}

// NamespaceID returns the ID of the namespace of the URL.
func (v Verified) NamespaceID() namespace.ID { return v.claims.namespaceID }

// Namespace returns the name of the namespace at the issue.
func (v Verified) Namespace() namespace.Name { return v.claims.namespace }

// Plugin returns the plugin name.
func (v Verified) Plugin() string { return v.claims.plugin }

// Version returns the plugin version.
func (v Verified) Version() string { return v.claims.version }

// Platform returns the OS and the arch of the archive name.
func (v Verified) Platform() Platform { return v.platform }

// Issuer returns the principal that asked for the URL.
func (v Verified) Issuer() Issuer { return v.claims.issuer }

// IssuanceID returns the random ID of the issue.
func (v Verified) IssuanceID() string { return v.issuanceID }

// KeyID returns the ID of the session key version that signed the URL.
func (v Verified) KeyID() string { return v.keyID }

// ExpiresAt returns the expiry of the URL.
func (v Verified) ExpiresAt() time.Time { return v.expiresAt }

// Signer signs and verifies plugin URLs with the purpose key of the session
// key ring. Only NewSigner makes one.
type Signer struct {
	keys sessionkeysvc.PurposeKeys
	now  func() time.Time
}

// NewSigner returns a signer over keys. It returns ErrInvalid for nil keys
// or a nil clock, and when the versions of keys retire before a URL ends, so
// that a normal rotation never ends a valid URL.
func NewSigner(keys sessionkeysvc.PurposeKeys, now func() time.Time) (*Signer, error) {
	if keys == nil || now == nil {
		return nil, fmt.Errorf("%w: no session key ring or no clock", ErrInvalid)
	}

	if keys.SealToRetire() <= Validity+ClockSkew {
		return nil, fmt.Errorf("%w: the session keys retire %s after their last signing, not later than a URL ends",
			ErrInvalid, keys.SealToRetire())
	}

	return &Signer{keys: keys, now: now}, nil
}

// Sign returns the URL of c, valid for Validity. It returns ErrInvalid for
// claims that NewClaims did not make, and ErrUnavailable when the ring cannot
// give a key.
func (s *Signer) Sign(ctx context.Context, c Claims) (URL, error) {
	// Defense in depth: NewClaims checks each field. This check stays so that
	// the zero Claims, or claims of a later edit, never get a signature.
	if err := c.check(); err != nil {
		return URL{}, err
	}

	key, err := s.keys.SigningKey(ctx, sessionkeysvc.PurposePluginDownloadURL())
	if err != nil {
		return URL{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	raw := make([]byte, issuanceBytes)
	if _, err := rand.Read(raw); err != nil {
		return URL{}, fmt.Errorf("%w: issuance ID: %w", ErrUnavailable, err)
	}

	issuance := hex.EncodeToString(raw)
	expires := s.now().Add(Validity).Truncate(time.Second)
	payload := encodePayload(c, issuance, expires.Unix())
	mac := key.MAC(message(payload))

	token := prefix + "." + key.KeyID() + "." + base64.RawURLEncoding.EncodeToString(payload) + "." +
		base64.RawURLEncoding.EncodeToString(mac)

	// Defense in depth: the allowlists bound each field, so the token fits.
	// This check stays so that a later field cannot make a token that Verify
	// refuses.
	if len(token) > MaxTokenBytes {
		return URL{}, fmt.Errorf("%w: the token is longer than %d bytes", ErrInvalid, MaxTokenBytes)
	}

	return URL{Token: token, KeyID: key.KeyID(), IssuanceID: issuance, ExpiresAt: expires}, nil
}

// Verify checks token and the archive name file. It returns an error that
// wraps one reason sentinel, or ErrUnavailable when the ring cannot give a
// key. It reads no database: the ring holds its versions in memory.
func (s *Signer) Verify(ctx context.Context, token, file string) (Verified, error) {
	parts, err := splitToken(token)
	if err != nil {
		return Verified{}, err
	}

	keyID, payloadText, macText := parts[1], parts[2], parts[3]

	payload, err := base64.RawURLEncoding.DecodeString(payloadText)
	if err != nil {
		return Verified{}, fmt.Errorf("%w: payload", ErrURLMalformed)
	}

	mac, err := base64.RawURLEncoding.DecodeString(macText)
	if err != nil {
		return Verified{}, fmt.Errorf("%w: MAC", ErrURLMalformed)
	}

	key, err := s.keys.VerifyingKey(ctx, sessionkeysvc.PurposePluginDownloadURL(), keyID)

	switch {
	case errors.Is(err, session.ErrPurposeKeyUnknown), errors.Is(err, session.ErrInvalid):
		return Verified{}, ErrURLKeyUnknown
	case err != nil:
		return Verified{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	// The compare is in constant time, in the ring.
	if key.Verify(message(payload), mac) != nil {
		return Verified{}, ErrURLMAC
	}

	return s.checkVerified(payload, keyID, file)
}

// checkVerified reads the payload that the MAC verified, checks its expiry and
// the archive name, and returns the verified URL.
func (s *Signer) checkVerified(payload []byte, keyID, file string) (Verified, error) {
	d, err := decodePayload(payload)
	if err != nil {
		return Verified{}, err
	}

	// Limit: the expiry is after now and at most the validity and the skew
	// after now, on the clock of this instance.
	now := s.now()
	end := time.Unix(d.expires, 0)

	if !end.After(now) || end.After(now.Add(Validity+ClockSkew)) {
		return Verified{}, ErrURLExpired
	}

	p, err := archivePlatform(file, d.claims.plugin, d.claims.version)
	if err != nil {
		return Verified{}, err
	}

	return Verified{claims: d.claims, keyID: keyID, issuanceID: d.issuance, expiresAt: end, platform: p}, nil
}

// splitToken checks the form of token and returns its four parts.
func splitToken(token string) ([]string, error) {
	// Boundary check: the length, the parts and the characters are checked
	// before any decode.
	if token == "" || len(token) > MaxTokenBytes {
		return nil, fmt.Errorf("%w: length", ErrURLMalformed)
	}

	parts := strings.Split(token, ".")
	if len(parts) != 4 || parts[0] != prefix {
		return nil, fmt.Errorf("%w: form", ErrURLMalformed)
	}

	if session.ValidKeyID(parts[1]) != nil {
		return nil, fmt.Errorf("%w: key ID", ErrURLMalformed)
	}

	if !base64URLRE.MatchString(parts[2]) || !base64URLRE.MatchString(parts[3]) ||
		len(parts[3]) != macTextLength {
		return nil, fmt.Errorf("%w: encoding", ErrURLMalformed)
	}

	return parts, nil
}

// archivePlatform returns the OS and the arch of the archive name file of
// plugin at version, or ErrURLFileMismatch.
func archivePlatform(file, plugin, version string) (Platform, error) {
	head := archivePrefix + plugin + "-v" + version + "-"

	rest, ok := strings.CutPrefix(file, head)
	if !ok {
		return Platform{}, ErrURLFileMismatch
	}

	rest, ok = strings.CutSuffix(rest, archiveSuffix)
	if !ok {
		return Platform{}, ErrURLFileMismatch
	}

	goos, arch, ok := strings.Cut(rest, "-")
	if !ok || !platformPartRE.MatchString(goos) || !platformPartRE.MatchString(arch) {
		return Platform{}, ErrURLFileMismatch
	}

	return Platform{OS: goos, Arch: arch}, nil
}

// message returns the MAC input of payload: the prefix and the payload. The
// ring adds the purpose label and the key ID.
func message(payload []byte) []byte {
	out := make([]byte, 0, len(prefix)+1+len(payload))
	out = append(out, prefix...)
	out = append(out, 0)

	return append(out, payload...)
}

// encodePayload returns the payload of c: its fields as netstrings, in a
// fixed order.
func encodePayload(c Claims, issuance string, expires int64) []byte {
	admin := "0"
	if c.issuer.Admin {
		admin = "1"
	}

	parts := []string{
		c.namespaceID.String(), c.namespace.String(), c.plugin, c.version,
		strconv.FormatInt(expires, decimal), c.issuer.Subject, string(c.issuer.Kind), admin, issuance,
		c.issuer.PrincipalID,
	}

	size := 0
	for _, p := range parts {
		size += netstringFrame + len(p)
	}

	out := make([]byte, 0, size)
	for _, p := range parts {
		out = strconv.AppendInt(out, int64(len(p)), decimal)
		out = append(out, ':')
		out = append(out, p...)
		out = append(out, ',')
	}

	return out
}

// payloadFields is the number of fields of a payload.
const payloadFields = 10

// decoded is a payload that the MAC verified.
type decoded struct {
	claims   Claims
	issuance string
	expires  int64
}

// decodePayload reads a payload that the MAC verified. It checks each field
// again: a payload of a later format, or of a bug, fails closed.
func decodePayload(payload []byte) (decoded, error) {
	fields := make([]string, 0, payloadFields)
	rest := payload

	for len(rest) > 0 {
		if len(fields) == payloadFields {
			return decoded{}, fmt.Errorf("%w: payload", ErrURLMalformed)
		}

		field, next, err := nextNetstring(rest)
		if err != nil {
			return decoded{}, fmt.Errorf("%w: payload", ErrURLMalformed)
		}

		fields, rest = append(fields, field), next
	}

	if len(fields) != payloadFields || (fields[7] != "0" && fields[7] != "1") ||
		!issuanceRE.MatchString(fields[8]) {
		return decoded{}, fmt.Errorf("%w: payload", ErrURLMalformed)
	}

	expires, err := strconv.ParseInt(fields[4], decimal, 64)
	if err != nil {
		return decoded{}, fmt.Errorf("%w: expiry", ErrURLMalformed)
	}

	c := Claims{
		namespaceID: namespace.ID(fields[0]), namespace: namespace.Name(fields[1]), plugin: fields[2],
		version: fields[3], issuer: Issuer{
			PrincipalID: fields[9], Subject: fields[5], Kind: identity.Kind(fields[6]), Admin: fields[7] == "1",
		},
	}

	if err := c.check(); err != nil {
		return decoded{}, fmt.Errorf("%w: payload", ErrURLMalformed)
	}

	return decoded{claims: c, issuance: fields[8], expires: expires}, nil
}

// nextNetstring reads one netstring from b and returns its value and the
// rest.
func nextNetstring(b []byte) (string, []byte, error) {
	colon := bytes.IndexByte(b[:min(len(b), decimal)], ':')
	if colon <= 0 {
		return "", nil, ErrURLMalformed
	}

	n, err := strconv.Atoi(string(b[:colon]))
	if err != nil || n < 0 || n > maxPartBytes || colon+1+n >= len(b) || b[colon+1+n] != ',' {
		return "", nil, ErrURLMalformed
	}

	return string(b[colon+1 : colon+1+n]), b[colon+2+n:], nil
}
