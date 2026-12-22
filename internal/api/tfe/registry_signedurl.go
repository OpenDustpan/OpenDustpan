package tfe

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

// A signed file URL of the registry protocols carries four query members: v
// (the format, "1"), kid (the ID of the session key version), expires (Unix
// seconds) and sig ("rf1." and the base64url MAC). The key is the purpose key
// PurposeRegistryFileURL of that session key version. Each instance of an
// installation reads the same session key ring, so each instance verifies a
// URL that another instance signed.
const (
	// RegistryURLValidity is how long a signed file URL stays valid. OpenTofu
	// fetches the files right after it reads the download document.
	RegistryURLValidity = 300 * time.Second
	// RegistryURLSkew is the difference between the clocks of two instances
	// that a verify accepts. A URL is valid for at most RegistryURLValidity
	// plus RegistryURLSkew on the clock of the instance that verifies it.
	RegistryURLSkew = 60 * time.Second
	// maxSignedQueryBytes is the longest query of a signed file URL that the
	// file routes read.
	maxSignedQueryBytes = 2048
	// signedURLFormat is the only format of a signed file URL.
	signedURLFormat = "1"
	// signedURLPrefix starts the sig member. No other value of the session
	// key ring has this prefix.
	signedURLPrefix = "rf1."
	// signedMACLength is the length of the base64url text of a MAC of 32
	// bytes without padding.
	signedMACLength = 43
	// decimal is the base of the numbers in a signed URL and its MAC input.
	decimal = 10
	// netstringFrame is the most bytes that a netstring adds to a field: 19
	// digits of a length, a colon and a comma.
	netstringFrame = 21
	// signedURLGateSubject is the subject of the audit entry of a refused
	// signed URL: the file routes have no signed-in principal.
	signedURLGateSubject = "registry-signed-url"
)

// The kinds of file that a signed URL names. Each kind is the first field of
// the MAC input, so a URL of one kind never opens a file of another kind.
const (
	signedKindProvider = "provider file"
	signedKindModule   = "module archive"
)

var (
	// errSignedURLInvalid reports a signed URL that is altered, expired, of
	// an unknown format, or signed with a session key version that the ring
	// does not hold. The handler answers 403.
	errSignedURLInvalid = errors.New("the signed file URL is not valid")
	// errSignedURLUnavailable reports a ring that cannot give a key now. The
	// handler answers 503 with Retry-After.
	errSignedURLUnavailable = errors.New("the session key ring cannot give a key now")
)

// URLKeys gives the purpose keys that sign and verify the file URLs. The
// session key ring implements it.
type URLKeys = sessionkeysvc.PurposeKeys

// urlSigner signs the file URLs of one answer with one purpose key.
type urlSigner struct {
	key     sessionkeysvc.PurposeKey
	expires int64
}

// signer returns the signer of one answer: the purpose key of the session key
// version that seals now, and the expiry of each URL of the answer.
func (s *registryState) signer(ctx context.Context) (urlSigner, error) {
	key, err := s.keys.SigningKey(ctx, sessionkeysvc.PurposeRegistryFileURL())
	if err != nil {
		return urlSigner{key: key, expires: 0}, fmt.Errorf("%w: %w", errSignedURLUnavailable, err)
	}

	return urlSigner{key: key, expires: s.now().Add(RegistryURLValidity).Unix()}, nil
}

// query returns the query of the signed URL of the file that kind and fields
// name.
func (u urlSigner) query(kind string, fields ...string) string {
	mac := u.key.MAC(signedPayload(kind, u.expires, fields))

	return "v=" + signedURLFormat + "&kid=" + url.QueryEscape(u.key.KeyID()) +
		"&expires=" + strconv.FormatInt(u.expires, 10) +
		"&sig=" + signedURLPrefix + base64.RawURLEncoding.EncodeToString(mac)
}

// signedPayload returns the MAC input of a signed URL: the format, the kind,
// the expiry and each field, each one as a netstring (its length in decimal,
// a colon, the bytes and a comma). No field can move into another field.
func signedPayload(kind string, expires int64, fields []string) []byte {
	parts := append([]string{signedURLFormat, kind, strconv.FormatInt(expires, decimal)}, fields...)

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

// signedQuery is the parsed query of a signed file URL.
type signedQuery struct {
	keyID   string
	expires int64
	mac     []byte
}

// parseSigned reads the query of a signed file URL with an allowlist: each of
// v, kid, expires and sig exactly once, the known format, a whole number of
// seconds and a MAC of the right form. Other members are ignored, so a client
// can add the archive member of a module.
func parseSigned(raw string) (signedQuery, error) {
	var none signedQuery

	// Boundary check: a long query is refused before it is parsed.
	if len(raw) > maxSignedQueryBytes {
		return none, fmt.Errorf("%w: the query is too long", errSignedURLInvalid)
	}

	q, err := url.ParseQuery(raw)
	if err != nil {
		return none, fmt.Errorf("%w: the query does not parse", errSignedURLInvalid)
	}

	members := map[string]string{"v": "", "kid": "", "expires": "", "sig": ""}
	for name := range members {
		values := q[name]
		if len(values) != 1 {
			return none, fmt.Errorf("%w: a member is missing or repeated", errSignedURLInvalid)
		}

		members[name] = values[0]
	}

	// Defense in depth: the session key ring refuses a key ID outside its form
	// too. This check stays so that the file routes do not rely on the ring to
	// check text from the query.
	if session.ValidKeyID(members["kid"]) != nil {
		return none, fmt.Errorf("%w: the key ID has the wrong form", errSignedURLInvalid)
	}

	// Fail closed: an unknown format is refused, also when its MAC is valid.
	if members["v"] != signedURLFormat {
		return none, fmt.Errorf("%w: an unknown format", errSignedURLInvalid)
	}

	expires, err := strconv.ParseInt(members["expires"], decimal, 64)
	if err != nil {
		return none, fmt.Errorf("%w: the expiry is not a number", errSignedURLInvalid)
	}

	encoded, ok := strings.CutPrefix(members["sig"], signedURLPrefix)
	if !ok || len(encoded) != signedMACLength {
		return none, fmt.Errorf("%w: the signature has the wrong form", errSignedURLInvalid)
	}

	mac, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return none, fmt.Errorf("%w: the signature has the wrong form", errSignedURLInvalid)
	}

	return signedQuery{keyID: members["kid"], expires: expires, mac: mac}, nil
}

// verifySigned checks the signed URL of r for the file that kind and fields
// name. It returns errSignedURLInvalid with a reason, or
// errSignedURLUnavailable. It reads no database: the session key ring holds
// its versions in memory.
func (s *registryState) verifySigned(ctx context.Context, r *http.Request, kind string, fields ...string) error {
	sq, err := parseSigned(r.URL.RawQuery)
	if err != nil {
		return err
	}

	// Limit: a URL is valid for at most the validity and the skew on this
	// clock. A URL with an expiry far in the future, which a leaked key could
	// make, is refused too.
	now := s.now().Unix()
	skew := int64(RegistryURLSkew / time.Second)

	if now > sq.expires+skew || sq.expires > now+int64(RegistryURLValidity/time.Second)+skew {
		return fmt.Errorf("%w: the URL expired or its expiry is too far", errSignedURLInvalid)
	}

	key, err := s.keys.VerifyingKey(ctx, sessionkeysvc.PurposeRegistryFileURL(), sq.keyID)

	switch {
	case errors.Is(err, session.ErrPurposeKeyUnknown), errors.Is(err, session.ErrInvalid):
		return fmt.Errorf("%w: an unknown or retired session key", errSignedURLInvalid)
	case err != nil:
		return fmt.Errorf("%w: %w", errSignedURLUnavailable, err)
	}

	// The compare is in constant time.
	if key.Verify(signedPayload(kind, sq.expires, fields), sq.mac) != nil {
		return fmt.Errorf("%w: the signature does not match", errSignedURLInvalid)
	}

	return nil
}

// refuseSigned answers a file request whose signed URL failed verifySigned.
// An invalid URL writes a denied audit entry, within the bound of the denial
// limiter, and answers 403. The entry and the answer hold no part of the
// query. A ring that cannot give a key answers 503 with Retry-After.
func (h *Handler) refuseSigned(w http.ResponseWriter, r *http.Request, ns namespace.Name, err error) {
	ctx := r.Context()

	if !errors.Is(err, errSignedURLInvalid) {
		h.signingUnavailable(ctx, w, err)

		return
	}

	// The file routes run before sign-in, so the entry names the check as its
	// subject.
	var gate identity.Principal

	gate.Subject = signedURLGateSubject

	h.registry.guard.RecordKeyed(ctx, r, gate, refusal.Denial{
		Action: identity.ActionRegistryRead, Object: identity.NamespaceObject(ns), Reason: err.Error(),
		ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: errcode.RegistrySignatureInvalid, ByClient: true})

	h.writeRegistryError(ctx, w, http.StatusForbidden,
		"signed file URL is not valid or expired: run tofu init again to get a new URL",
		errcode.RegistrySignatureInvalid)
}

// signingUnavailable answers 503 with Retry-After when the session key ring
// cannot sign or verify now, for example when its reload from the database
// fails.
func (h *Handler) signingUnavailable(ctx context.Context, w http.ResponseWriter, err error) {
	h.logger.WarnContext(ctx, "registry file URL key unavailable", slog.String("error", err.Error()))

	w.Header().Set("Retry-After", "5")
	h.writeRegistryError(ctx, w, http.StatusServiceUnavailable,
		"database unavailable: try again after the Retry-After time", errcode.NamespaceUnavailable)
}
