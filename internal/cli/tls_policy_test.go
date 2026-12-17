package cli_test

import (
	"crypto/tls"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func legacyServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(w, `{"collections":[]}`); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	policy, err := tlspolicy.New(true, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.TLS = &tls.Config{MinVersion: policy.Listener(), MaxVersion: policy.Listener()}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func legacyServerCA(t *testing.T, srv *httptest.Server) string {
	t.Helper()

	ca := filepath.Join(t.TempDir(), "ca.pem")
	cert := pem.EncodeToMemory(&pem.Block{Headers: nil, Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(ca, cert, 0o600); err != nil {
		t.Fatal(err)
	}

	return ca
}

// The command reads the token and the TLS setting from the environment.
func TestInventoryClientTLSPolicy(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")
	srv := legacyServer(t)
	ca := legacyServerCA(t, srv)

	for _, tc := range []struct {
		name     string
		flags    []string
		variable string
		allow    bool
	}{
		{"system roots", nil, "", false},
		{"custom roots", []string{"--ca-file", ca}, "", false},
		{"flag", []string{"--ca-file", ca, "--allow-tls12"}, "", true},
		{"variable", []string{"--ca-file", ca}, "true", true},
		{"flag overrides variable", []string{"--ca-file", ca, "--allow-tls12=false"}, "true", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ALLOW_TLS12", tc.variable)
			args := append([]string{"--server", srv.URL}, tc.flags...)
			args = append(args, "team")
			err := cli.CollectionList(t.Context(), args, io.Discard, io.Discard)
			if tc.allow {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, tlspolicy.ErrVersionRefused) ||
				!strings.Contains(err.Error(), srv.Listener.Addr().String()) ||
				!strings.Contains(err.Error(), "--allow-tls12") {
				t.Fatalf("got %v, want TLS version refusal with address and flag", err)
			}
		})
	}
}

func TestAllowTLS12Flag(t *testing.T) {
	t.Parallel()
	err := cli.CollectionList(t.Context(), []string{"--allow-tls12=yes"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "allow-tls12") || !strings.Contains(err.Error(), "bool") {
		t.Fatalf("want invalid boolean flag error, got %v", err)
	}
}

func TestRegistryClientTLSPolicy(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN_FILE", "")
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")
	t.Setenv("DUSTPAN_ALLOW_TLS12", "")

	srv := legacyServer(t)
	ca := legacyServerCA(t, srv)

	keys := cli.RegistryCommand("keys list", "listRegistryKeys", "")
	args := []string{"--server", srv.URL, "--namespace", "acme", "--ca-file", ca}
	if err := keys.Run(t.Context(), args, io.Discard, io.Discard); !errors.Is(err, tlspolicy.ErrVersionRefused) {
		t.Fatalf("default registry client = %v, want TLS version refusal", err)
	}

	args = append([]string{"--allow-tls12"}, args...)
	if err := keys.Run(t.Context(), args, io.Discard, io.Discard); err != nil {
		t.Fatalf("explicit TLS 1.2 opt-in: %v", err)
	}
}
