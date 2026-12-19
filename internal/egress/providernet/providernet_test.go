package providernet_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/egress/providernet"
	"opendustpan.org/opendustpan/pkg/setting"
)

var errRead = errors.New("the settings cannot be read")

// certPEM returns a self-signed certificate in PEM, a CA when ca is true.
func certPEM(t *testing.T, ca bool) []byte {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}

	var tmpl x509.Certificate

	var subject pkix.Name

	subject.CommonName = "Test CA"
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatalf("serial: %v", err)
	}

	tmpl.SerialNumber = serial
	tmpl.Subject = subject
	tmpl.NotBefore = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	tmpl.NotAfter = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	tmpl.BasicConstraintsValid = true
	tmpl.IsCA = ca
	tmpl.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature

	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("certificate: %v", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: der})
}

func encode(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func declaration(t *testing.T, key string) setting.Declaration {
	t.Helper()

	decls := providernet.SettingDeclarations()
	for i := range decls {
		if decls[i].Key == key {
			return decls[i]
		}
	}

	t.Fatalf("no declaration for %s", key)

	return providernet.SettingDeclarations()[0]
}

func TestSettingDeclarations(t *testing.T) {
	t.Parallel()

	decls := providernet.SettingDeclarations()
	for i := range decls {
		d := &decls[i]
		if err := d.Validate(); err != nil {
			t.Errorf("%s: %v", d.Key, err)
		}

		if !d.Database || d.Default != "" || d.ReducesSecurity == nil || d.Check == nil ||
			d.Level != setting.LevelInstallation {
			t.Errorf("%s: the declaration is not an installation setting of the database, empty by default", d.Key)
		}
	}
}

func TestCACertificatesValue(t *testing.T) {
	t.Parallel()

	ca, other := certPEM(t, true), certPEM(t, true)
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Headers: nil, Bytes: []byte("private-key-marker")})
	caBlock, _ := pem.Decode(ca)
	// A valid CA certificate with a header, so that only the check of the
	// headers refuses it.
	headers := pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Headers: map[string]string{"A": "b"}, Bytes: caBlock.Bytes,
	})
	bad := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: []byte("x")})
	wrongType := pem.EncodeToMemory(&pem.Block{Type: "TRUSTED CERTIFICATE", Headers: nil, Bytes: caBlock.Bytes})
	many := bytes.Repeat(ca, providernet.MaxCACertificates+1)

	d := declaration(t, providernet.SettingCACertificates)

	for _, tc := range []struct {
		name  string
		value string
		ok    bool
	}{
		{"empty", "", true},
		{"one CA", encode(ca), true},
		{"two CAs", encode(slices.Concat(ca, other)), true},
		{"raw PEM with new lines", string(ca), false},
		{"not base64", "private-key-marker!", false},
		{"base64 with new lines", base64.StdEncoding.EncodeToString(ca)[:20] + "\n", false},
		{"private key", encode(key), false},
		{"CA and private key", encode(slices.Concat(ca, key)), false},
		{"leaf certificate", encode(certPEM(t, false)), false},
		{"text before", encode(append([]byte("private-key-marker\n"), ca...)), false},
		{"text after", encode(slices.Concat(ca, []byte("private-key-marker"))), false},
		{"block with headers", encode(headers), false},
		{"bad certificate", encode(bad), false},
		{"CA under another block type", encode(wrongType), false},
		{"too many", encode(many), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := d.CheckValue(tc.value)
			if (err == nil) != tc.ok {
				t.Fatalf("CheckValue = %v, want ok %v", err, tc.ok)
			}

			// Defense in depth: the parse refuses the value alone, without the
			// check of the settings service.
			if _, perr := providernet.ParseCACertificates(tc.value); (perr == nil) != tc.ok &&
				!strings.ContainsAny(tc.value, "\n") {
				t.Fatalf("ParseCACertificates = %v, want ok %v", perr, tc.ok)
			}

			if err != nil && strings.Contains(err.Error(), "private-key-marker") {
				t.Error("the error message echoes the value")
			}
		})
	}
}

func TestNetworksValue(t *testing.T) {
	t.Parallel()

	d := declaration(t, providernet.SettingNetworks)

	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{"", true},
		{"vault.internal:8200=ns-team", true},
		{"127.0.0.1:8200=*", false},
		{"169.254.169.254:80=*", false},
		{"0.0.0.0/0=*", false},
		{"vault.internal:8200=team", false},
		{"vault.internal:8200=ns-team\n10.0.0.0/8=*", false},
		{strings.Repeat("a", providernet.MaxNetworksBytes+1), false},
	} {
		t.Run(tc.value[:min(len(tc.value), 30)], func(t *testing.T) {
			t.Parallel()

			if err := d.CheckValue(tc.value); (err == nil) != tc.ok {
				t.Errorf("CheckValue = %v, want ok %v", err, tc.ok)
			}
		})
	}
}

func TestReducesSecurity(t *testing.T) {
	t.Parallel()

	ca, other := certPEM(t, true), certPEM(t, true)
	both := encode(slices.Concat(ca, other))
	networks := declaration(t, providernet.SettingNetworks).ReducesSecurity
	cas := declaration(t, providernet.SettingCACertificates).ReducesSecurity

	for _, tc := range []struct {
		reduces   func(old, next string) bool
		name      string
		old, next string
		want      bool
	}{
		{networks, "networks: add an entry", "", "vault.internal:8200=ns-a", true},
		{networks, "networks: add a namespace", "vault.internal:8200=ns-a", "vault.internal:8200=ns-a,ns-b", true},
		{networks, "networks: remove an entry", "vault.internal:8200=ns-a", "", false},
		{networks, "networks: narrow a range", "10.0.0.0/8=*", "10.20.0.0/16=*", false},
		{networks, "networks: old does not parse", "bad", "", true},
		{networks, "networks: next does not parse", "", "bad", true},
		{cas, "CAs: add a CA", encode(ca), both, true},
		{cas, "CAs: from none", "", encode(ca), true},
		{cas, "CAs: remove a CA", both, encode(other), false},
		{cas, "CAs: clear", both, "", false},
		{cas, "CAs: old does not parse", "bad", "", true},
		{cas, "CAs: next does not parse", "", "bad", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.reduces(tc.old, tc.next); got != tc.want {
				t.Errorf("ReducesSecurity = %v, want %v", got, tc.want)
			}
		})
	}
}

// reader answers one value for each key, or one error.
type reader struct {
	err    error
	values map[string]string
}

func (r reader) Effective(_ context.Context, _ setting.Scope, key string) (setting.Item, error) {
	decls := providernet.SettingDeclarations()
	for i := range decls {
		if decls[i].Key != key {
			continue
		}

		value := r.values[key]

		return setting.Effective(decls[i], &value, nil), r.err
	}

	return setting.Effective(providernet.SettingDeclarations()[0], nil, nil), errRead
}

func TestReadConfigFailsClosed(t *testing.T) {
	t.Parallel()

	ca := encode(certPEM(t, true))
	var nilService *setting.Service

	for _, tc := range []struct {
		read providernet.Read
		name string
		ok   bool
	}{
		{reader{err: nil, values: map[string]string{
			providernet.SettingNetworks: "vault.internal:8200=ns-team", providernet.SettingCACertificates: ca,
		}}, "valid", true},
		{nil, "no reader", false},
		{nilService, "nil settings service", false},
		{reader{err: errRead, values: nil}, "read error", false},
		{reader{err: nil, values: map[string]string{providernet.SettingNetworks: "127.0.0.1:80=*"}}, "loopback from the static layer", false},
		{reader{err: nil, values: map[string]string{providernet.SettingNetworks: "0.0.0.0/0=*"}}, "wide range from a restore", false},
		{reader{err: nil, values: map[string]string{providernet.SettingCACertificates: "bad"}}, "CA bundle that does not parse", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := providernet.ReadConfig(t.Context(), tc.read)
			if (err == nil) != tc.ok {
				t.Fatalf("ReadConfig = %v, want ok %v", err, tc.ok)
			}

			if tc.ok {
				if len(cfg.CACertificates) != 1 {
					t.Error("ReadConfig did not read the CA")
				}

				return
			}

			if cfg.CACertificates != nil ||
				providernet.CheckDial(cfg.Networks, "ns-team", "vault.internal", "tcp", "10.1.2.3:8200") == nil {
				t.Error("a failed read opened a private destination or trusts a CA")
			}
		})
	}
}
