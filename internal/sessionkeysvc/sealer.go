package sessionkeysvc

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/pkg/session"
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
func sealedEncoding() *base64.Encoding {
	return base64.RawURLEncoding.Strict()
}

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

	if raw == "" || len(raw) > session.MaxCookieValue {
		return none, session.ErrCookieMalformed
	}

	format, rest, ok := strings.Cut(raw, ".")
	if !ok || format != sealFormat {
		return none, session.ErrCookieMalformed
	}

	id, body, ok := strings.Cut(rest, ".")
	if !ok || session.ValidKeyID(id) != nil {
		return none, session.ErrCookieMalformed
	}

	sealed, err := sealedEncoding().DecodeString(body)
	if err != nil || len(sealed) < gcmNonceSize+gcmTagSize {
		return none, session.ErrCookieMalformed
	}

	return parsedValue{keyID: id, sealed: sealed}, nil
}

// seal marshals v, seals it with the version that seals now, and returns the
// value. It returns ErrInvalid for a plaintext over MaxCookiePlaintext.
func (r *Ring) seal(ctx context.Context, kind string, v any, extra ...string) (string, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("%w: encode the %s value", session.ErrInvalid, kind)
	}

	if len(plain) > session.MaxCookiePlaintext {
		return "", fmt.Errorf(
			"%w: the %s value is longer than %d bytes",
			session.ErrInvalid,
			kind,
			session.MaxCookiePlaintext,
		)
	}

	k, err := r.sealingKey(ctx)
	if err != nil {
		return "", err
	}

	nonce := make([]byte, gcmNonceSize)
	_, _ = rand.Read(nonce)

	sealed := k.aead.Seal(nonce, nonce, plain, sealAAD(kind, k.id, extra...))
	r.countSeal(k.id)

	return sealFormat + "." + k.id + "." + sealedEncoding().EncodeToString(sealed), nil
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
			return "", session.ErrCookieKeyUnknown
		}

		return "", err
	}

	plain, err := k.aead.Open(nil, p.sealed[:gcmNonceSize], p.sealed[gcmNonceSize:], sealAAD(kind, k.id, extra...))
	if err != nil {
		return "", session.ErrCookieOpen
	}

	// Defense in depth: a seal never makes a plaintext over the limit, and
	// the value limit bounds the plaintext too. This check stays so that a
	// value of another seal code cannot give the decoder more.
	if len(plain) > session.MaxCookiePlaintext {
		return "", session.ErrCookieOpen
	}

	// The decoder refuses an unknown member and a duplicate member.
	if err := json.Unmarshal(plain, v, json.RejectUnknownMembers(true)); err != nil {
		return "", session.ErrCookieOpen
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

func wireOfClaims(c session.Claims) wireClaims {
	return wireClaims{
		SignInAt: wireTime(c.SignInAt), AuthTime: wireTime(c.AuthTime), MFAAt: wireTime(c.MFAAt),
		FreshAt: wireTime(c.FreshAt), IdleDeadline: wireTime(c.IdleDeadline),
		AbsoluteDeadline: wireTime(c.AbsoluteDeadline), PrincipalID: c.PrincipalID, SignInID: c.SignInID,
		Provider: c.Provider, FreshKind: string(c.FreshKind), Restriction: string(c.Restriction),
		Generation: c.Generation, RefreshKey: bytesOf32(c.RefreshKey), CSRF: bytesOf32(c.CSRF),
	}
}

func (w wireClaims) claims() (session.Claims, error) {
	refresh, okRefresh := fixed32(w.RefreshKey)
	csrf, okCSRF := fixed32(w.CSRF)

	if !okRefresh || !okCSRF {
		var none session.Claims

		return none, session.ErrCookieOpen
	}

	return session.Claims{
		SignInAt:         timeOfWire(w.SignInAt),
		AuthTime:         timeOfWire(w.AuthTime),
		MFAAt:            timeOfWire(w.MFAAt),
		FreshAt:          timeOfWire(w.FreshAt),
		IdleDeadline:     timeOfWire(w.IdleDeadline),
		AbsoluteDeadline: timeOfWire(w.AbsoluteDeadline),
		PrincipalID:      w.PrincipalID,
		SignInID:         w.SignInID,
		Provider:         w.Provider,
		FreshKind:        session.FreshKind(w.FreshKind),
		Restriction:      session.Restriction(w.Restriction),
		Generation:       w.Generation,
		RefreshKey:       refresh,
		CSRF:             session.CSRF(csrf),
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
	DirectoryURL     string `json:"directoryURL,omitempty"`
	DirectorySubject string `json:"directorySubject,omitempty"`
	DirectoryVersion int64  `json:"directoryVersion,omitempty"`
	CreatedAt        int64  `json:"createdAt,omitzero"`
	ExpiresAt        int64  `json:"expiresAt"`
	AuthTime         int64  `json:"authTime,omitzero"`
	PrincipalID      string `json:"principalID,omitzero"`
	Provider         string `json:"provider,omitzero"`
	Restriction      string `json:"restriction,omitzero"`
	Generation       uint64 `json:"generation,omitzero"`
	RefreshKey       []byte `json:"refreshKey,omitzero"`
	// Counts holds the name and the source of each count.
	Counts [][2]string `json:"counts,omitzero"`
}

// wireChallenge is a challenge cookie in a sealed value.
type wireChallenge struct {
	CreatedAt int64  `json:"createdAt,omitzero"`
	ExpiresAt int64  `json:"expiresAt"`
	Kind      string `json:"kind,omitzero"`
	Challenge []byte `json:"challenge,omitzero"`
}

// wireNonce is a server nonce in a sealed value.
type wireNonce struct {
	At int64 `json:"at"`
}

// RingSealer is the Sealer of a Ring. Only Ring.Sealer makes one.
type RingSealer struct {
	r *Ring
}

// SealAccess implements Sealer. It returns ErrInvalid for an expiry that is
// not after the time of issue, or that is more than AccessLifetime after it, and
// for claims with no session generation.
func (s RingSealer) SealAccess(ctx context.Context, c session.AccessClaims) (string, error) {
	if c.IssuedAt.IsZero() || !c.ExpiresAt.After(c.IssuedAt) || c.ExpiresAt.Sub(c.IssuedAt) > session.AccessLifetime {
		return "", fmt.Errorf(
			"%w: an access cookie expires after its issue and within %s",
			session.ErrInvalid,
			session.AccessLifetime,
		)
	}

	// Defense in depth: the start of a session refuses a session with no
	// generation. This check stays so that a caller with claims from another
	// source gets no cookie, and the log names the cause. It does not rely on
	// the start.
	if c.Generation == 0 {
		return "", fmt.Errorf("%w: an access cookie needs the session generation of its session", session.ErrInvalid)
	}

	return s.r.seal(ctx, session.AccessCookie, wireAccess{
		Claims: wireOfClaims(c.Claims), IssuedAt: wireTime(c.IssuedAt), ExpiresAt: wireTime(c.ExpiresAt),
	})
}

// OpenAccess implements Sealer.
func (s RingSealer) OpenAccess(ctx context.Context, raw string, now time.Time) (session.AccessClaims, error) {
	var w wireAccess

	var none session.AccessClaims

	id, err := s.r.open(ctx, session.AccessCookie, raw, &w)
	if err != nil {
		return none, err
	}

	claims, err := w.Claims.claims()
	if err != nil {
		return none, err
	}

	expires := timeOfWire(w.ExpiresAt)
	if expires.IsZero() || !now.Before(expires) {
		return none, session.ErrCookieExpired
	}

	return session.AccessClaims{Claims: claims, IssuedAt: timeOfWire(w.IssuedAt), ExpiresAt: expires, KeyID: id}, nil
}

// SealRefresh implements Sealer.
func (s RingSealer) SealRefresh(ctx context.Context, c session.RefreshClaims) (string, error) {
	return s.r.seal(ctx, session.RefreshCookie, wireRefresh{Claims: wireOfClaims(c.Claims)})
}

// OpenRefresh implements Sealer.
func (s RingSealer) OpenRefresh(ctx context.Context, raw string) (session.RefreshClaims, error) {
	var w wireRefresh

	var none session.RefreshClaims

	id, err := s.r.open(ctx, session.RefreshCookie, raw, &w)
	if err != nil {
		return none, err
	}

	claims, err := w.Claims.claims()
	if err != nil {
		return none, err
	}

	return session.RefreshClaims{Claims: claims, KeyID: id}, nil
}

// validConnectionID returns ErrInvalid for an empty connection ID or one
// with a zero byte, which the associated data cannot separate.
func validConnectionID(id string) error {
	if id == "" || strings.ContainsRune(id, 0) {
		return fmt.Errorf("%w: a Git host connection ID", session.ErrInvalid)
	}

	return nil
}

// SealForge implements Sealer. It returns ErrInvalid for an empty connection
// ID or a zero expiry.
func (s RingSealer) SealForge(ctx context.Context, c session.ForgeClaims) (string, error) {
	if err := validConnectionID(c.ConnectionID); err != nil {
		return "", err
	}

	if c.ExpiresAt.IsZero() {
		return "", fmt.Errorf("%w: a Git host token cookie needs an expiry", session.ErrInvalid)
	}

	return s.r.seal(ctx, session.ForgeCookiePrefix, wireForge{
		ExpiresAt: wireTime(c.ExpiresAt), ConnectionID: c.ConnectionID, ForgeUserID: c.ForgeUserID,
		SignInID: c.SignInID, Generation: c.Generation, Token: c.Token.Reveal(),
	}, c.ConnectionID)
}

// OpenForge implements Sealer.
func (s RingSealer) OpenForge(
	ctx context.Context,
	raw, connectionID string,
	now time.Time,
) (session.ForgeClaims, error) {
	var w wireForge

	var none session.ForgeClaims

	if validConnectionID(connectionID) != nil {
		return none, session.ErrCookieOpen
	}

	id, err := s.r.open(ctx, session.ForgeCookiePrefix, raw, &w, connectionID)
	if err != nil {
		return none, err
	}

	// Defense in depth: the associated data binds the connection ID, so a
	// value of another connection does not open. This check stays so that a
	// change of the associated data cannot let one through.
	if w.ConnectionID != connectionID {
		return none, session.ErrCookieOpen
	}

	expires := timeOfWire(w.ExpiresAt)
	if expires.IsZero() || !now.Before(expires) {
		return none, session.ErrCookieExpired
	}

	return session.ForgeClaims{
		ExpiresAt: expires, ConnectionID: w.ConnectionID, ForgeUserID: w.ForgeUserID, SignInID: w.SignInID,
		KeyID: id, Generation: w.Generation, Token: session.NewForgeToken(w.Token),
	}, nil
}

// RingStateSealer is the StateSealer of a Ring. Only Ring.StateSealer makes
// one.
type RingStateSealer struct {
	r *Ring
}

// storedVersion checks the durable ring without changing the schedule for
// opening cookies of unknown versions.
func (r *Ring) storedVersion(ctx context.Context, id string) (bool, error) {
	keys, err := r.store.ListKeys(ctx)
	if err != nil {
		return false, fmt.Errorf("read the sign-in request keys: %w", err)
	}

	for i := range keys {
		if keys[i].ID == id {
			return true, nil
		}
	}

	return false, nil
}

// prepareRequest reloads a replica that still seals with the old ring or
// that last saw an empty ring while the installation was in maintenance.
func (r *Ring) prepareRequest(ctx context.Context) error {
	k, err := r.sealingKey(ctx)
	if errors.Is(err, session.ErrNoSealingKey) {
		return r.Reload(ctx)
	}

	if err != nil {
		return err
	}

	present, err := r.storedVersion(ctx, k.id)
	if err != nil {
		return err
	}

	if !present {
		return r.Reload(ctx)
	}

	return nil
}

// SealRequest implements StateSealer. It returns ErrInvalid for a zero
// expiry.
func (s RingStateSealer) SealRequest(ctx context.Context, c session.RequestClaims) (string, error) {
	if c.Request.ExpiresAt.IsZero() {
		return "", fmt.Errorf("%w: a sign-in request needs an expiry", session.ErrInvalid)
	}

	if err := s.r.prepareRequest(ctx); err != nil {
		return "", err
	}

	q := c.Request

	return s.r.seal(ctx, session.SignInRequestCookie, wireRequest{
		CreatedAt: wireTime(q.CreatedAt), ExpiresAt: wireTime(q.ExpiresAt), Provider: q.Provider,
		Nonce: q.Nonce, Verifier: q.Verifier, ReturnPath: q.ReturnPath, MaxAge: int64(q.MaxAge),
		HasMaxAge: q.HasMaxAge, StateDigest: bytesOf32(c.StateDigest), RefreshKey: bytesOf32(c.RefreshKey),
	})
}

// OpenRequest implements StateSealer.
func (s RingStateSealer) OpenRequest(ctx context.Context, raw string, now time.Time) (session.RequestClaims, error) {
	claims, _, err := s.OpenBoundRequest(ctx, raw, now)

	return claims, err
}

// OpenBoundRequest returns the version that authenticated the cookie. A
// replica can still hold a key removed by a restore on another replica.
func (s RingStateSealer) OpenBoundRequest(
	ctx context.Context,
	raw string,
	now time.Time,
) (session.RequestClaims, string, error) {
	var w wireRequest

	var none session.RequestClaims

	id, err := s.r.open(ctx, session.SignInRequestCookie, raw, &w)
	if err != nil {
		return none, "", err
	}

	digest, okDigest := fixed32(w.StateDigest)
	refresh, okRefresh := fixed32(w.RefreshKey)

	if !okDigest || !okRefresh {
		return none, "", session.ErrCookieOpen
	}

	expires := timeOfWire(w.ExpiresAt)
	if expires.IsZero() || !now.Before(expires) {
		return none, "", session.ErrCookieExpired
	}

	// Defense in depth: the session write checks this version under lock.
	// This check refuses an old cookie before contacting the provider, even
	// when the local ring still opens it.
	ok, err := s.r.storedVersion(ctx, id)
	if err != nil {
		return none, "", err
	}

	if !ok {
		return none, "", session.ErrCookieKeyUnknown
	}

	return session.RequestClaims{
		Request: session.Request{
			CreatedAt: timeOfWire(w.CreatedAt), ExpiresAt: expires, Provider: w.Provider, Nonce: w.Nonce,
			Verifier: w.Verifier, ReturnPath: w.ReturnPath, MaxAge: time.Duration(w.MaxAge), HasMaxAge: w.HasMaxAge,
		},
		StateDigest: session.Digest(digest), RefreshKey: refresh,
	}, id, nil
}

// SealPending implements StateSealer. It returns ErrInvalid for a zero
// expiry.
func (s RingStateSealer) SealPending(ctx context.Context, c session.PendingClaims) (string, error) {
	if c.ExpiresAt.IsZero() {
		return "", fmt.Errorf("%w: a pending sign-in needs an expiry", session.ErrInvalid)
	}

	return s.r.seal(ctx, session.PendingCookie, wirePending{
		CreatedAt: wireTime(c.CreatedAt), ExpiresAt: wireTime(c.ExpiresAt), AuthTime: wireTime(c.AuthTime),
		PrincipalID: c.PrincipalID, Provider: c.Provider,
		DirectoryURL: c.DirectoryURL, DirectorySubject: c.DirectorySubject, DirectoryVersion: c.DirectoryVersion,
		Restriction: string(c.Restriction),
		Generation:  c.Generation, RefreshKey: bytesOf32(c.RefreshKey), Counts: c.Counts,
	})
}

// OpenPending implements StateSealer.
func (s RingStateSealer) OpenPending(ctx context.Context, raw string, now time.Time) (session.PendingClaims, error) {
	var w wirePending

	var none session.PendingClaims

	if _, err := s.r.open(ctx, session.PendingCookie, raw, &w); err != nil {
		return none, err
	}

	refresh, ok := fixed32(w.RefreshKey)
	if !ok {
		return none, session.ErrCookieOpen
	}

	expires := timeOfWire(w.ExpiresAt)
	if expires.IsZero() || !now.Before(expires) {
		return none, session.ErrCookieExpired
	}

	return session.PendingClaims{
		CreatedAt: timeOfWire(w.CreatedAt), ExpiresAt: expires, AuthTime: timeOfWire(w.AuthTime),
		PrincipalID: w.PrincipalID, Provider: w.Provider,
		DirectoryURL: w.DirectoryURL, DirectorySubject: w.DirectorySubject, DirectoryVersion: w.DirectoryVersion,
		Restriction: session.Restriction(w.Restriction),
		Generation:  w.Generation, RefreshKey: refresh, Counts: w.Counts,
	}, nil
}

// SealChallenge implements signinchallenge.Sealer.
func (s RingStateSealer) SealChallenge(ctx context.Context, c signinchallenge.Claims) (string, error) {
	if c.ExpiresAt.IsZero() || c.Kind == "" || c.Challenge == [signinchallenge.Size]byte{} {
		return "", fmt.Errorf("%w: a challenge cookie needs an expiry, a kind and a challenge", session.ErrInvalid)
	}

	return s.r.seal(ctx, signinchallenge.Cookie, wireChallenge{
		CreatedAt: wireTime(c.CreatedAt), ExpiresAt: wireTime(c.ExpiresAt), Kind: c.Kind,
		Challenge: bytesOf32(c.Challenge),
	})
}

// OpenChallenge implements signinchallenge.Sealer. It returns ErrCookieOpen for a value
// with no kind or with a challenge of another size.
func (s RingStateSealer) OpenChallenge(
	ctx context.Context, raw string, now time.Time,
) (signinchallenge.Claims, error) {
	var w wireChallenge

	var none signinchallenge.Claims

	if _, err := s.r.open(ctx, signinchallenge.Cookie, raw, &w); err != nil {
		return none, err
	}

	// Defense in depth: SealChallenge refuses such a value. This check stays
	// so that a value of another seal code never gives an empty challenge,
	// which a response without a challenge would match.
	challenge, ok := fixed32(w.Challenge)
	if !ok || w.Kind == "" || challenge == [signinchallenge.Size]byte{} {
		return none, session.ErrCookieOpen
	}

	expires := timeOfWire(w.ExpiresAt)
	if expires.IsZero() || !now.Before(expires) {
		return none, session.ErrCookieExpired
	}

	return signinchallenge.Claims{
		CreatedAt: timeOfWire(w.CreatedAt), ExpiresAt: expires, Kind: w.Kind, Challenge: challenge,
	}, nil
}

// SealNonce implements StateSealer. It returns ErrInvalid for the zero time.
func (s RingStateSealer) SealNonce(ctx context.Context, at time.Time) (string, error) {
	if at.IsZero() {
		return "", fmt.Errorf("%w: a nonce needs a time", session.ErrInvalid)
	}

	return s.r.seal(ctx, nonceKind, wireNonce{At: wireTime(at)})
}

// OpenNonce implements StateSealer.
func (s RingStateSealer) OpenNonce(ctx context.Context, raw string, now time.Time) (time.Time, error) {
	var w wireNonce

	if _, err := s.r.open(ctx, nonceKind, raw, &w); err != nil {
		return time.Time{}, err
	}

	at := timeOfWire(w.At)
	if at.IsZero() || now.Sub(at) > session.NonceWindow || at.Sub(now) > session.NonceFutureTolerance {
		return time.Time{}, session.ErrNonceStale
	}

	return at, nil
}
