package session

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The seal of a cookie or a nonce. A sealed value is
// "v1.<key ID>.<base64url(nonce, ciphertext)>". The ciphertext is
// AES-256-GCM with a random 96-bit nonce, and the associated data is the
// format version, the name of the kind, the key ID and, for a Git host
// token cookie, the connection ID, each separated by a zero byte. So a value
// of one kind, of another key ID or of another connection never opens.

// sealFormat is the format version of a sealed value.
const sealFormat = "v1"

// nonceKind is the name of the kind of a server nonce in the associated data.
const nonceKind = "dpop-nonce"

// gcmNonceSize and gcmTagSize are the sizes of the AES-GCM nonce and tag.
const (
	gcmNonceSize = 12
	gcmTagSize   = 16
)

// sealedEncoding is the base64 encoding of the sealed part: URL-safe, no
// padding, and strict, so each value has one text.
var sealedEncoding = base64.RawURLEncoding.Strict()

// sealAAD returns the associated data of a seal of kind with the key id and
// the extra parts. None of the parts holds a zero byte: the kind is a
// constant, the key ID passed ValidKeyID, and a connection ID that holds one
// is refused before.
func sealAAD(kind, id string, extra ...string) []byte {
	parts := append([]string{sealFormat, kind, id}, extra...)

	return []byte(strings.Join(parts, "\x00"))
}

// parsedValue is a sealed value after the checks of its form.
type parsedValue struct {
	keyID  string
	sealed []byte
}

// parseSealed checks the length and the form of raw before any open. It
// returns ErrCookieMalformed for a value that is empty, longer than
// MaxCookieValue, of another format, with a key ID outside ValidKeyID, or
// with a sealed part that is not strict base64url or too short.
func parseSealed(raw string) (parsedValue, error) {
	none := parsedValue{keyID: "", sealed: nil}

	if raw == "" || len(raw) > MaxCookieValue {
		return none, ErrCookieMalformed
	}

	format, rest, ok := strings.Cut(raw, ".")
	if !ok || format != sealFormat {
		return none, ErrCookieMalformed
	}

	id, body, ok := strings.Cut(rest, ".")
	if !ok || ValidKeyID(id) != nil {
		return none, ErrCookieMalformed
	}

	sealed, err := sealedEncoding.DecodeString(body)
	if err != nil || len(sealed) < gcmNonceSize+gcmTagSize {
		return none, ErrCookieMalformed
	}

	return parsedValue{keyID: id, sealed: sealed}, nil
}

// seal marshals v, seals it with the version that seals now, and returns the
// value. It returns ErrInvalid for a plaintext over MaxCookiePlaintext.
func (r *Ring) seal(ctx context.Context, kind string, v any, extra ...string) (string, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("%w: encode the %s value", ErrInvalid, kind)
	}

	if len(plain) > MaxCookiePlaintext {
		return "", fmt.Errorf("%w: the %s value is longer than %d bytes", ErrInvalid, kind, MaxCookiePlaintext)
	}

	k, err := r.sealingKey(ctx)
	if err != nil {
		return "", err
	}

	nonce := make([]byte, gcmNonceSize)
	_, _ = rand.Read(nonce)

	sealed := k.aead.Seal(nonce, nonce, plain, sealAAD(kind, k.id, extra...))
	r.countSeal(k.id)

	return sealFormat + "." + k.id + "." + sealedEncoding.EncodeToString(sealed), nil
}

// open opens raw as a value of kind into v, and returns the key ID of the
// value. The errors are ErrCookieMalformed, ErrCookieKeyUnknown,
// ErrRingStale and ErrCookieOpen. No error holds a part of raw.
func (r *Ring) open(ctx context.Context, kind, raw string, v any, extra ...string) (string, error) {
	p, err := parseSealed(raw)
	if err != nil {
		return "", err
	}

	k, err := r.openingKey(ctx, p.keyID)
	if err != nil {
		if errors.Is(err, errKeyUnknown) {
			return "", ErrCookieKeyUnknown
		}

		return "", err
	}

	plain, err := k.aead.Open(nil, p.sealed[:gcmNonceSize], p.sealed[gcmNonceSize:], sealAAD(kind, k.id, extra...))
	if err != nil {
		return "", ErrCookieOpen
	}

	// Defense in depth: a seal never makes a plaintext over the limit, and
	// the value limit bounds the plaintext too. This check stays so that a
	// value of another seal code cannot give the decoder more.
	if len(plain) > MaxCookiePlaintext {
		return "", ErrCookieOpen
	}

	// The decoder refuses an unknown member and a duplicate member.
	if err := json.Unmarshal(plain, v, json.RejectUnknownMembers(true)); err != nil {
		return "", ErrCookieOpen
	}

	return k.id, nil
}

// wireTime is a time in a sealed value: Unix milliseconds, 0 for the zero
// time.
func wireTime(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}

	return t.UnixMilli()
}

// timeOfWire reverses wireTime.
func timeOfWire(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}

	return time.UnixMilli(ms).UTC()
}

// fixed32 copies b into a 32-byte array. It returns false when b has
// another length and is not empty: an empty b is the zero array.
func fixed32(b []byte) ([32]byte, bool) {
	var out [32]byte

	if len(b) == 0 {
		return out, true
	}

	if len(b) != len(out) {
		return out, false
	}

	copy(out[:], b)

	return out, true
}

// bytesOf32 returns b, or nil for the zero array.
func bytesOf32(b [32]byte) []byte {
	if b == [32]byte{} {
		return nil
	}

	return b[:]
}

// wireClaims are the shared claims in a sealed value.
type wireClaims struct {
	SignInAt         int64  `json:"signInAt,omitzero"`
	AuthTime         int64  `json:"authTime,omitzero"`
	MFAAt            int64  `json:"mfaAt,omitzero"`
	FreshAt          int64  `json:"freshAt,omitzero"`
	IdleDeadline     int64  `json:"idleDeadline,omitzero"`
	AbsoluteDeadline int64  `json:"absoluteDeadline,omitzero"`
	PrincipalID      string `json:"principalID,omitzero"`
	SignInID         string `json:"signInID,omitzero"`
	Provider         string `json:"provider,omitzero"`
	FreshKind        string `json:"freshKind,omitzero"`
	Restriction      string `json:"restriction,omitzero"`
	Generation       uint64 `json:"generation,omitzero"`
	RefreshKey       []byte `json:"refreshKey,omitzero"`
	CSRF             []byte `json:"csrf,omitzero"`
}

func wireOfClaims(c Claims) wireClaims {
	return wireClaims{
		SignInAt: wireTime(c.SignInAt), AuthTime: wireTime(c.AuthTime), MFAAt: wireTime(c.MFAAt),
		FreshAt: wireTime(c.FreshAt), IdleDeadline: wireTime(c.IdleDeadline),
		AbsoluteDeadline: wireTime(c.AbsoluteDeadline), PrincipalID: c.PrincipalID, SignInID: c.SignInID,
		Provider: c.Provider, FreshKind: string(c.FreshKind), Restriction: string(c.Restriction),
		Generation: c.Generation, RefreshKey: bytesOf32(c.RefreshKey), CSRF: bytesOf32(c.CSRF),
	}
}

func (w wireClaims) claims() (Claims, error) {
	refresh, okRefresh := fixed32(w.RefreshKey)
	csrf, okCSRF := fixed32(w.CSRF)

	if !okRefresh || !okCSRF {
		return Claims{}, ErrCookieOpen //nolint:exhaustruct // The zero claims go with an error.
	}

	return Claims{
		SignInAt: timeOfWire(w.SignInAt), AuthTime: timeOfWire(w.AuthTime), MFAAt: timeOfWire(w.MFAAt),
		FreshAt: timeOfWire(w.FreshAt), IdleDeadline: timeOfWire(w.IdleDeadline),
		AbsoluteDeadline: timeOfWire(w.AbsoluteDeadline), PrincipalID: w.PrincipalID, SignInID: w.SignInID,
		Provider: w.Provider, FreshKind: FreshKind(w.FreshKind), Restriction: Restriction(w.Restriction),
		Generation: w.Generation, RefreshKey: refresh, CSRF: CSRF(csrf),
	}, nil
}

// wireAccess is an access cookie in a sealed value.
type wireAccess struct {
	Claims    wireClaims `json:"claims"`
	IssuedAt  int64      `json:"issuedAt"`
	ExpiresAt int64      `json:"expiresAt"`
}

// wireRefresh is a refresh cookie in a sealed value.
type wireRefresh struct {
	Claims wireClaims `json:"claims"`
}

// wireForge is a Git host token cookie in a sealed value.
type wireForge struct {
	ExpiresAt    int64  `json:"expiresAt"`
	ConnectionID string `json:"connectionID"`
	ForgeUserID  string `json:"forgeUserID,omitzero"`
	SignInID     string `json:"signInID,omitzero"`
	Generation   uint64 `json:"generation,omitzero"`
	Token        string `json:"token,omitzero"`
}

// wireRequest is a sign-in request cookie in a sealed value.
type wireRequest struct {
	CreatedAt   int64  `json:"createdAt,omitzero"`
	ExpiresAt   int64  `json:"expiresAt"`
	Provider    string `json:"provider,omitzero"`
	Nonce       string `json:"nonce,omitzero"`
	Verifier    string `json:"verifier,omitzero"`
	ReturnPath  string `json:"returnPath,omitzero"`
	MaxAge      int64  `json:"maxAge,omitzero"`
	HasMaxAge   bool   `json:"hasMaxAge,omitzero"`
	StateDigest []byte `json:"stateDigest,omitzero"`
	RefreshKey  []byte `json:"refreshKey,omitzero"`
}

// wirePending is a pending sign-in cookie in a sealed value.
type wirePending struct {
	CreatedAt   int64  `json:"createdAt,omitzero"`
	ExpiresAt   int64  `json:"expiresAt"`
	AuthTime    int64  `json:"authTime,omitzero"`
	PrincipalID string `json:"principalID,omitzero"`
	Provider    string `json:"provider,omitzero"`
	Restriction string `json:"restriction,omitzero"`
	Generation  uint64 `json:"generation,omitzero"`
	RefreshKey  []byte `json:"refreshKey,omitzero"`
}

// wireNonce is a server nonce in a sealed value.
type wireNonce struct {
	At int64 `json:"at"`
}

// ringSealer is the Sealer of a Ring.
type ringSealer struct {
	r *Ring
}

// SealAccess implements Sealer. It returns ErrInvalid for an expiry that is
// not after the time of issue, or that is more than AccessLifetime after it.
func (s ringSealer) SealAccess(ctx context.Context, c AccessClaims) (string, error) {
	if c.IssuedAt.IsZero() || !c.ExpiresAt.After(c.IssuedAt) || c.ExpiresAt.Sub(c.IssuedAt) > AccessLifetime {
		return "", fmt.Errorf("%w: an access cookie expires after its issue and within %s", ErrInvalid, AccessLifetime)
	}

	return s.r.seal(ctx, AccessCookie, wireAccess{
		Claims: wireOfClaims(c.Claims), IssuedAt: wireTime(c.IssuedAt), ExpiresAt: wireTime(c.ExpiresAt),
	})
}

// OpenAccess implements Sealer.
func (s ringSealer) OpenAccess(ctx context.Context, raw string, now time.Time) (AccessClaims, error) {
	var w wireAccess

	none := AccessClaims{} //nolint:exhaustruct // The zero claims go with an error.

	id, err := s.r.open(ctx, AccessCookie, raw, &w)
	if err != nil {
		return none, err
	}

	claims, err := w.Claims.claims()
	if err != nil {
		return none, err
	}

	expires := timeOfWire(w.ExpiresAt)
	if expires.IsZero() || !now.Before(expires) {
		return none, ErrCookieExpired
	}

	return AccessClaims{Claims: claims, IssuedAt: timeOfWire(w.IssuedAt), ExpiresAt: expires, KeyID: id}, nil
}

// SealRefresh implements Sealer.
func (s ringSealer) SealRefresh(ctx context.Context, c RefreshClaims) (string, error) {
	return s.r.seal(ctx, RefreshCookie, wireRefresh{Claims: wireOfClaims(c.Claims)})
}

// OpenRefresh implements Sealer.
func (s ringSealer) OpenRefresh(ctx context.Context, raw string) (RefreshClaims, error) {
	var w wireRefresh

	none := RefreshClaims{} //nolint:exhaustruct // The zero claims go with an error.

	id, err := s.r.open(ctx, RefreshCookie, raw, &w)
	if err != nil {
		return none, err
	}

	claims, err := w.Claims.claims()
	if err != nil {
		return none, err
	}

	return RefreshClaims{Claims: claims, KeyID: id}, nil
}

// validConnectionID returns ErrInvalid for an empty connection ID or one
// with a zero byte, which the associated data cannot separate.
func validConnectionID(id string) error {
	if id == "" || strings.ContainsRune(id, 0) {
		return fmt.Errorf("%w: a Git host connection ID", ErrInvalid)
	}

	return nil
}

// SealForge implements Sealer. It returns ErrInvalid for an empty connection
// ID or a zero expiry.
func (s ringSealer) SealForge(ctx context.Context, c ForgeClaims) (string, error) {
	if err := validConnectionID(c.ConnectionID); err != nil {
		return "", err
	}

	if c.ExpiresAt.IsZero() {
		return "", fmt.Errorf("%w: a Git host token cookie needs an expiry", ErrInvalid)
	}

	return s.r.seal(ctx, ForgeCookiePrefix, wireForge{
		ExpiresAt: wireTime(c.ExpiresAt), ConnectionID: c.ConnectionID, ForgeUserID: c.ForgeUserID,
		SignInID: c.SignInID, Generation: c.Generation, Token: c.Token.Reveal(),
	}, c.ConnectionID)
}

// OpenForge implements Sealer.
func (s ringSealer) OpenForge(ctx context.Context, raw, connectionID string, now time.Time) (ForgeClaims, error) {
	var w wireForge

	none := ForgeClaims{} //nolint:exhaustruct // The zero claims go with an error.

	if validConnectionID(connectionID) != nil {
		return none, ErrCookieOpen
	}

	id, err := s.r.open(ctx, ForgeCookiePrefix, raw, &w, connectionID)
	if err != nil {
		return none, err
	}

	// Defense in depth: the associated data binds the connection ID, so a
	// value of another connection does not open. This check stays so that a
	// change of the associated data cannot let one through.
	if w.ConnectionID != connectionID {
		return none, ErrCookieOpen
	}

	expires := timeOfWire(w.ExpiresAt)
	if expires.IsZero() || !now.Before(expires) {
		return none, ErrCookieExpired
	}

	return ForgeClaims{
		ExpiresAt: expires, ConnectionID: w.ConnectionID, ForgeUserID: w.ForgeUserID, SignInID: w.SignInID,
		KeyID: id, Generation: w.Generation, Token: NewForgeToken(w.Token),
	}, nil
}

// ringStateSealer is the StateSealer of a Ring.
type ringStateSealer struct {
	r *Ring
}

// SealRequest implements StateSealer. It returns ErrInvalid for a zero
// expiry.
func (s ringStateSealer) SealRequest(ctx context.Context, c RequestClaims) (string, error) {
	if c.Request.ExpiresAt.IsZero() {
		return "", fmt.Errorf("%w: a sign-in request needs an expiry", ErrInvalid)
	}

	q := c.Request

	return s.r.seal(ctx, SignInRequestCookie, wireRequest{
		CreatedAt: wireTime(q.CreatedAt), ExpiresAt: wireTime(q.ExpiresAt), Provider: q.Provider,
		Nonce: q.Nonce, Verifier: q.Verifier, ReturnPath: q.ReturnPath, MaxAge: int64(q.MaxAge),
		HasMaxAge: q.HasMaxAge, StateDigest: bytesOf32(c.StateDigest), RefreshKey: bytesOf32(c.RefreshKey),
	})
}

// OpenRequest implements StateSealer.
func (s ringStateSealer) OpenRequest(ctx context.Context, raw string, now time.Time) (RequestClaims, error) {
	var w wireRequest

	none := RequestClaims{} //nolint:exhaustruct // The zero claims go with an error.

	if _, err := s.r.open(ctx, SignInRequestCookie, raw, &w); err != nil {
		return none, err
	}

	digest, okDigest := fixed32(w.StateDigest)
	refresh, okRefresh := fixed32(w.RefreshKey)

	if !okDigest || !okRefresh {
		return none, ErrCookieOpen
	}

	expires := timeOfWire(w.ExpiresAt)
	if expires.IsZero() || !now.Before(expires) {
		return none, ErrCookieExpired
	}

	return RequestClaims{
		Request: Request{
			CreatedAt: timeOfWire(w.CreatedAt), ExpiresAt: expires, Provider: w.Provider, Nonce: w.Nonce,
			Verifier: w.Verifier, ReturnPath: w.ReturnPath, MaxAge: time.Duration(w.MaxAge), HasMaxAge: w.HasMaxAge,
		},
		StateDigest: Digest(digest), RefreshKey: refresh,
	}, nil
}

// SealPending implements StateSealer. It returns ErrInvalid for a zero
// expiry.
func (s ringStateSealer) SealPending(ctx context.Context, c PendingClaims) (string, error) {
	if c.ExpiresAt.IsZero() {
		return "", fmt.Errorf("%w: a pending sign-in needs an expiry", ErrInvalid)
	}

	return s.r.seal(ctx, PendingCookie, wirePending{
		CreatedAt: wireTime(c.CreatedAt), ExpiresAt: wireTime(c.ExpiresAt), AuthTime: wireTime(c.AuthTime),
		PrincipalID: c.PrincipalID, Provider: c.Provider, Restriction: string(c.Restriction),
		Generation: c.Generation, RefreshKey: bytesOf32(c.RefreshKey),
	})
}

// OpenPending implements StateSealer.
func (s ringStateSealer) OpenPending(ctx context.Context, raw string, now time.Time) (PendingClaims, error) {
	var w wirePending

	none := PendingClaims{} //nolint:exhaustruct // The zero claims go with an error.

	if _, err := s.r.open(ctx, PendingCookie, raw, &w); err != nil {
		return none, err
	}

	refresh, ok := fixed32(w.RefreshKey)
	if !ok {
		return none, ErrCookieOpen
	}

	expires := timeOfWire(w.ExpiresAt)
	if expires.IsZero() || !now.Before(expires) {
		return none, ErrCookieExpired
	}

	return PendingClaims{
		CreatedAt: timeOfWire(w.CreatedAt), ExpiresAt: expires, AuthTime: timeOfWire(w.AuthTime),
		PrincipalID: w.PrincipalID, Provider: w.Provider, Restriction: Restriction(w.Restriction),
		Generation: w.Generation, RefreshKey: refresh,
	}, nil
}

// SealNonce implements StateSealer. It returns ErrInvalid for the zero time.
func (s ringStateSealer) SealNonce(ctx context.Context, at time.Time) (string, error) {
	if at.IsZero() {
		return "", fmt.Errorf("%w: a nonce needs a time", ErrInvalid)
	}

	return s.r.seal(ctx, nonceKind, wireNonce{At: wireTime(at)})
}

// OpenNonce implements StateSealer.
func (s ringStateSealer) OpenNonce(ctx context.Context, raw string, now time.Time) (time.Time, error) {
	var w wireNonce

	if _, err := s.r.open(ctx, nonceKind, raw, &w); err != nil {
		return time.Time{}, err
	}

	at := timeOfWire(w.At)
	if at.IsZero() || now.Sub(at) > NonceWindow || at.Sub(now) > NonceFutureTolerance {
		return time.Time{}, ErrNonceStale
	}

	return at, nil
}
