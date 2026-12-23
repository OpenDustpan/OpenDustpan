package gowebauthn_test

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"testing"

	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
)

// BenchmarkVerifyAssertion measures the complete check of a response of a
// passkey with an ECDSA P-256 key: the parse, the checks of the protocol and the
// signature. One place of a lane of the passkey sign-in does this work.
func BenchmarkVerifyAssertion(b *testing.B) {
	const origin = "https://dustpan.example.com"

	rp, err := gowebauthn.New(origin)
	if err != nil {
		b.Fatalf("relying party: %v", err)
	}

	auth := webauthntest.New("dustpan.example.com", origin)
	person := mfa.Person{ID: "prn-ana", Name: "ana", DisplayName: "Ana"}
	challenge := make([]byte, mfa.ChallengeBytes)

	cred, err := webauthntest.NewCredential([]byte(person.ID), false)
	if err != nil {
		b.Fatalf("credential: %v", err)
	}

	created, err := auth.Register(cred, webauthntest.For(challenge))
	if err != nil {
		b.Fatalf("register: %v", err)
	}

	reg, err := rp.VerifyCreation(person, challenge, created)
	if err != nil {
		b.Fatalf("check the registration: %v", err)
	}

	var key mfa.Passkey

	key.PersonID, key.CredentialID, key.PublicKey = person.ID, reg.CredentialID, reg.PublicKey

	response, err := auth.Assert(cred, webauthntest.For(challenge))
	if err != nil {
		b.Fatalf("assert: %v", err)
	}

	b.ReportAllocs()

	for b.Loop() {
		if _, err := rp.VerifyAssertion(mfa.CeremonySignIn, person, key, challenge, response); err != nil {
			b.Fatalf("check the response: %v", err)
		}
	}
}

// BenchmarkSignature measures only the signature check of each kind of key that
// a passkey can have.
func BenchmarkSignature(b *testing.B) {
	message := make([]byte, 101)
	digest := sha256.Sum256(message)

	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		b.Fatalf("P-256 key: %v", err)
	}

	ecSignature, err := ecdsa.SignASN1(rand.Reader, ec, digest[:])
	if err != nil {
		b.Fatalf("P-256 signature: %v", err)
	}

	edPublic, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		b.Fatalf("Ed25519 key: %v", err)
	}

	edSignature := ed25519.Sign(ed, message)

	rs, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		b.Fatalf("RSA key: %v", err)
	}

	rsSignature, err := rsa.SignPKCS1v15(rand.Reader, rs, crypto.SHA256, digest[:])
	if err != nil {
		b.Fatalf("RSA signature: %v", err)
	}

	for name, check := range map[string]func() bool{
		"ES256": func() bool { return ecdsa.VerifyASN1(&ec.PublicKey, digest[:], ecSignature) },
		"EdDSA": func() bool { return ed25519.Verify(edPublic, message, edSignature) },
		"RS256": func() bool {
			return rsa.VerifyPKCS1v15(&rs.PublicKey, crypto.SHA256, digest[:], rsSignature) == nil
		},
	} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				if !check() {
					b.Fatal("the check refused a good signature")
				}
			}
		})
	}
}
