//go:build e2e

package e2e_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/url"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/audit"
)

func TestMtlsProofRefusals(t *testing.T) {
	t.Parallel()
	if e2e.UseBinaryServer() {
		t.Skip("the binary listener does not request client certificates")
	}
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			skipWithoutStore(t, store)
			mtlsRefusals(t, store)
		})
	}
}

func mtlsRefusals(t *testing.T, store e2e.Store) {
	t.Helper()
	bundle, ca, key := proofCA(t, "workload CA")
	_, other, foreign := proofCA(t, "untrusted CA")
	// Fixed dates: the valid leaf covers 2020 to 2100, and the expired leaf
	// ended in 2021. The server checks them against its own clock.
	valid := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	ended := time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC)
	good := proofLeaf(t, ca, key, valid, 1)
	forwarded := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: good.Certificate[0]})
	cases := []struct {
		code   string
		leaf   *tls.Certificate
		header string
	}{
		{"mtls.no-client-certificate", nil, `Cert="` + url.QueryEscape(string(forwarded)) + `"`},
		{"mtls.unknown-issuer", proofLeaf(t, other, foreign, valid, 2), ""},
		{"mtls.expired", proofLeaf(t, ca, key, ended, 3), ""},
		// Production has no revocation source. A valid chain must still fail closed.
		{"mtls.revocation-unknown", good, ""},
	}
	for _, c := range cases {
		t.Run(c.code, func(t *testing.T) {
			// Denial audits are rate limited per namespace. Isolate each case.
			env := e2e.NewEnvWithClientCert(t.Context(), t, store)
			trustSessionStep(t.Context(), t, env, &trustStep{
				name:  "save workload CA",
				want:  http.StatusCreated,
				check: nil,
				req: e2e.HeaderedSessionRequest{
					Method:    http.MethodPost,
					Path:      trustBundlesPath,
					Body:      `{"pem":` + jsonText(t, bundle) + `}`,
					IfMatch:   "",
					UserAgent: trustRuleAgent,
				},
			})
			checkProofResponse(t, env, c.leaf, c.header, c.code)
			checkProofAudit(t, env, 1)
		})
	}
}

func proofLeaf(
	t *testing.T,
	ca *x509.Certificate,
	signer *ecdsa.PrivateKey,
	end time.Time,
	serial int64,
) *tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := new(x509.Certificate)
	leaf.SerialNumber = big.NewInt(serial)
	leaf.NotBefore = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	leaf.NotAfter = end
	leaf.KeyUsage = x509.KeyUsageDigitalSignature
	leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	id, err := url.Parse("spiffe://example.org/deploy")
	if err != nil {
		t.Fatal(err)
	}
	leaf.URIs = []*url.URL{id}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	cert := new(tls.Certificate)
	cert.Certificate = [][]byte{der}
	cert.PrivateKey = key
	return cert
}

func checkProofResponse(t *testing.T, env *e2e.Env, leaf *tls.Certificate, header, code string) {
	t.Helper()
	client := env.BrowserClient(t)
	base, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected a TLS transport")
	}
	// A new connection per case ensures each handshake presents its own identity.
	tr := base.Clone()
	defer tr.CloseIdleConnections()
	if leaf != nil {
		tr.TLSClientConfig.Certificates = []tls.Certificate{*leaf}
	}
	client.Transport = tr
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, env.URL+exchangePath, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if header != "" {
		req.Header.Set("X-Forwarded-Client-Cert", header)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("close exchange response: %v", closeErr)
		}
	}()
	var doc map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["token"]; ok {
		t.Error("refusal returned a token field")
	}
	if resp.StatusCode != http.StatusUnauthorized || doc["errorCode"] != code {
		t.Errorf("got %d %v, want 401 %s", resp.StatusCode, doc["errorCode"], code)
	}
}

func checkProofAudit(t *testing.T, env *e2e.Env, want int) {
	t.Helper()
	entries, err := env.AuditEntries(t.Context(), e2e.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range entries {
		entry := &entries[i]
		if entry.Action != "trust-rule:exchange" {
			continue
		}
		count++
		if entry.Outcome != audit.OutcomeDenied || entry.TokenID != "" {
			t.Error("expected denial without a token ID")
		}
	}
	if count != want {
		t.Errorf("got %d exchange entries, want %d", count, want)
	}
}
