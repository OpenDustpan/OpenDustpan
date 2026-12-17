// Package fakecred builds fake credentials for tests at run time.
//
// A test that checks the refusal or the masking of a credential needs a URL
// with a user name and a password. If the source holds that text as one
// literal, a secret scanner reports it. This package joins the parts when the
// test runs, so the source never holds the text. Only test code imports this
// package. The binary does not link it.
package fakecred

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"time"
)

// URL returns scheme://user:password@host followed by path, built from its
// parts with net/url. The host can hold a port. An empty path gives no slash
// after the host. A path that does not start with a slash gets one. A path
// that starts with a slash keeps it, and the slash is not doubled. An empty
// password gives "user:@".
func URL(scheme, user, password, host, path string) string {
	if path != "" {
		path = "/" + strings.TrimPrefix(path, "/")
	}
	u := url.URL{
		Scheme: scheme,
		User:   url.UserPassword(user, password),
		Host:   host,
		Path:   path,
	}
	return u.String()
}

const (
	keyBits    = 2048
	serialBits = 62
	backdate   = time.Hour
	validFor   = 24 * time.Hour
)

var errNilKey = errors.New("signing certificate: key is nil")

// SigningKey returns a new RSA-2048 private key for a test. The test makes the
// key when it runs, so no key text is in the source.
func SigningKey() (*rsa.PrivateKey, error) {
	key, err := rsa.GenerateKey(rand.Reader, keyBits)
	if err != nil {
		return nil, fmt.Errorf("generate signing key: %w", err)
	}
	return key, nil
}

// SigningCertificate returns the DER bytes of a self-signed certificate for
// key. The subject is commonName. The certificate is valid from one hour
// before the call to 24 hours after it.
func SigningCertificate(key *rsa.PrivateKey, commonName string) ([]byte, error) {
	if key == nil {
		return nil, errNilKey
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), serialBits))
	if err != nil {
		return nil, fmt.Errorf("signing certificate serial: %w", err)
	}
	now := time.Now()
	//nolint:exhaustruct_v5 // A test certificate needs only these fields.
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             now.Add(-backdate),
		NotAfter:              now.Add(validFor),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("signing certificate: %w", err)
	}
	return der, nil
}
