// Package proxytest is the token issuer of an identity-aware proxy for tests.
// It serves its public key as a JWKS over TLS, and signs the token that the
// proxy puts into a header. A test can sign a token with a key that the issuer
// does not publish, and count the reads of the key. The binary never links it.
package proxytest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Values of the tokens and of the header that carries them.
const (
	// Header is the name of the header.
	Header = "X-Auth-Token"
	// Issuer is the iss claim.
	Issuer = "https://proxy.example"
	// Audience is the aud claim.
	Audience = "dustpan"
	// keyID is the ID of the key.
	keyID = "key-1"
	// lifetime is the time from the iat claim to the exp claim.
	lifetime = 5 * time.Minute
)

// Proxy is the issuer. It is safe for concurrent use.
type Proxy struct {
	srv   *httptest.Server
	now   func() time.Time
	key   ed25519.PrivateKey
	other ed25519.PrivateKey
	reads atomic.Int64
}

// New starts a Proxy with the clock now. The test cleanup closes it.
func New(tb testing.TB, now func() time.Time) *Proxy {
	tb.Helper()

	p := &Proxy{srv: nil, now: now, key: newKey(tb), other: newKey(tb), reads: atomic.Int64{}}
	p.srv = httptest.NewTLSServer(http.HandlerFunc(p.serveKeys))
	tb.Cleanup(p.srv.Close)

	return p
}

// newKey returns a new signing key.
func newKey(tb testing.TB) ed25519.PrivateKey {
	tb.Helper()

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		tb.Fatalf("generate key: %v", err)
	}

	return key
}

// KeyURL returns the URL of the JWKS.
func (p *Proxy) KeyURL() string { return p.srv.URL + "/jwks.json" }

// KeyReads returns the number of reads of the JWKS.
func (p *Proxy) KeyReads() int64 { return p.reads.Load() }

// Certificate returns the certificate of the server.
func (p *Proxy) Certificate() *x509.Certificate { return p.srv.Certificate() }

// RootCAs returns a pool with the certificate of the server.
func (p *Proxy) RootCAs() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(p.srv.Certificate())

	return pool
}

// Token returns the token of the person sub.
func (p *Proxy) Token(tb testing.TB, sub string) string {
	tb.Helper()

	return sign(tb, p.key, p.claims(sub, p.now()))
}

// ForgedToken returns the token of the person sub, signed with a key that the
// issuer does not publish.
func (p *Proxy) ForgedToken(tb testing.TB, sub string) string {
	tb.Helper()

	return sign(tb, p.other, p.claims(sub, p.now()))
}

// ExpiredToken returns a token of the person sub that expired one hour ago.
func (p *Proxy) ExpiredToken(tb testing.TB, sub string) string {
	tb.Helper()

	return sign(tb, p.key, p.claims(sub, p.now().Add(-time.Hour-lifetime)))
}

// claims returns the claims of the person sub at the time at.
func (*Proxy) claims(sub string, at time.Time) map[string]any {
	return map[string]any{
		"iss": Issuer, "aud": Audience, "sub": sub, "iat": at.Unix(), "exp": at.Add(lifetime).Unix(),
	}
}

// sign returns the compact JWT of claims, signed with key.
func sign(tb testing.TB, key ed25519.PrivateKey, claims map[string]any) string {
	tb.Helper()

	header, err := json.Marshal(map[string]any{"alg": "EdDSA", "kid": keyID, "typ": "JWT"})
	if err != nil {
		tb.Fatalf("marshal header: %v", err)
	}

	body, err := json.Marshal(claims)
	if err != nil {
		tb.Fatalf("marshal claims: %v", err)
	}

	enc := base64.RawURLEncoding.EncodeToString
	input := enc(header) + "." + enc(body)

	return input + "." + enc(ed25519.Sign(key, []byte(input)))
}

// serveKeys serves the JWKS.
func (p *Proxy) serveKeys(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/jwks.json" {
		http.NotFound(w, r)

		return
	}

	p.reads.Add(1)

	public, ok := p.key.Public().(ed25519.PublicKey)
	if !ok {
		http.Error(w, "no key", http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "application/json")

	err := json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
		"kty": "OKP", "crv": tls.Ed25519.String(), "x": base64.RawURLEncoding.EncodeToString(public),
		"kid": keyID, "alg": "EdDSA", "use": "sig",
	}}})
	if err != nil {
		return
	}
}
