// Package adaptertest builds the endpoint of an adapter test: a connection
// document that points at a local fake server, a dial guard that allows the
// loopback port of that server and nothing else, and a secret reader that
// returns a canary credential.
package adaptertest

import (
	"context"
	"encoding/json"
	"net/netip"
	"net/url"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/modeladapter"
)

// Credential is the secret value that the test reader returns. No log, error
// or record may hold it.
const Credential = "sk-canary-credential-91c2" //nolint:gosec // A canary value of a test, not a credential.

// HMACKey returns the key of the installation in a test.
func HMACKey() []byte { return []byte("0123456789abcdef0123456789abcdef") }

// maxTokens is the output token limit of the test document.
const maxTokens = 4096

// Document returns the connection document of a test as a map, so a test
// edits one field. The model server is at baseURL.
func Document(format, baseURL string) map[string]any {
	return map[string]any{
		"version": 1, "format": format, "baseURL": baseURL, "model": "test-model",
		"auth":         map[string]any{"header": "Authorization", "prefix": "Bearer ", "secret": "itm-test"},
		"outputTokens": map[string]any{"field": "max_tokens", "max": maxTokens},
		"tools":        map[string]any{"choice": "auto", "parallel": "omit"},
	}
}

// Endpoint parses doc and returns the endpoint for it. The guard allows the
// loopback port of the base URL only.
func Endpoint(t *testing.T, doc map[string]any) *modeladapter.Endpoint {
	t.Helper()

	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("Marshal(doc) = %v", err)
	}

	spec, err := agent.ParseConnectionSpec(raw)
	if err != nil {
		t.Fatalf("ParseConnectionSpec() = %v", err)
	}

	base, ok := doc["baseURL"].(string)
	if !ok {
		t.Fatal("the document has no baseURL")
	}

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("Parse(%q) = %v", base, err)
	}

	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("port of %q: %v", base, err)
	}

	guard := egress.NewDialGuard(egress.Allowlist{Hosts: nil, CIDRs: []egress.CIDRRule{
		{CIDR: netip.MustParsePrefix("127.0.0.0/8"), Port: port, HTTP: true},
	}}, false)

	return &modeladapter.Endpoint{
		Settings: spec.Settings(),
		Path:     "",
		Open: func(context.Context, agent.SecretRef) ([]byte, error) {
			return []byte(Credential), nil
		},
		Client:      modeladapter.NewClient(guard),
		Clock:       func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
		Log:         nil,
		HMACKey:     HMACKey(),
		Accept:      "",
		IdleTimeout: 0,
	}
}
