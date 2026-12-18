package fakecred_test

import (
	"crypto/x509"
	"net/url"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
)

func TestURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                               string
		scheme, user, password, host, path string
		want                               string
	}{
		{"user and password", "https", "user", "pw", "hooks.example.com", "x", "https://user:pw@hooks.example.com/x"},
		{"empty path", "https", "u", "p", "host", "", "https://u:p@host"},
		{"path with a leading slash", "https", "u", "p", "host", "/x", "https://u:p@host/x"},
		{"path without a leading slash", "https", "u", "p", "host", "x", "https://u:p@host/x"},
		{"only a slash", "https", "u", "p", "host", "/", "https://u:p@host/"},
		{
			"empty password",
			"https",
			"user",
			"",
			"git.example.com",
			"acme/infra.git",
			"https://user:@git.example.com/acme/infra.git",
		},
		{"port", "https", "user", "pw", "127.0.0.1:1", "", "https://user:pw@127.0.0.1:1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := fakecred.URL(tt.scheme, tt.user, tt.password, tt.host, tt.path)
			if got != tt.want {
				t.Fatalf("URL = %q, want %q", got, tt.want)
			}
			u, err := url.Parse(got)
			if err != nil {
				t.Fatalf("parse %q: %v", got, err)
			}
			pw, ok := u.User.Password()
			if u.User.Username() != tt.user || !ok || pw != tt.password {
				t.Fatalf("user info of %q = %q, want %q and %q", got, u.User, tt.user, tt.password)
			}
		})
	}
}

func TestURLEscapesSpecialCharacters(t *testing.T) {
	t.Parallel()
	got := fakecred.URL("https", "us@er", "p:w/", "host", "")
	u, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse %q: %v", got, err)
	}
	pw, _ := u.User.Password()
	if u.User.Username() != "us@er" || pw != "p:w/" || u.Host != "host" {
		t.Fatalf("round trip of %q gave %q, %q, %q", got, u.User.Username(), pw, u.Host)
	}
}

func TestSigningCertificate(t *testing.T) {
	t.Parallel()
	key, err := fakecred.SigningKey()
	if err != nil {
		t.Fatal(err)
	}
	if key.N.BitLen() != 3072 {
		t.Fatalf("key size = %d, want 3072", key.N.BitLen())
	}
	der, err := fakecred.SigningCertificate(key, "idp.example.test")
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	if cert.Subject.CommonName != "idp.example.test" {
		t.Fatalf("common name = %q", cert.Subject.CommonName)
	}
	if err := cert.CheckSignatureFrom(cert); err != nil {
		t.Fatalf("not self-signed: %v", err)
	}
	if _, err := fakecred.SigningCertificate(nil, "x"); err == nil {
		t.Fatal("a nil key must fail")
	}
}
