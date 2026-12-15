package client_test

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

	"opendustpan.org/opendustpan/internal/cli/client"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func legacyServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			if _, err := io.WriteString(w, `{"id":"b1"}`); err != nil {
				t.Errorf("write response: %v", err)
			}
			return
		}
		if _, err := io.WriteString(w, `{"id":"b1","state":"succeeded","manifest":{}}`); err != nil {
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

// The command reads the token and the TLS setting from the environment.
func TestBackupClientTLSPolicy(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "test-token")
	srv := legacyServer(t)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	cert := pem.EncodeToMemory(&pem.Block{Headers: nil, Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(ca, cert, 0o600); err != nil {
		t.Fatal(err)
	}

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

			err := client.BackupCommand(t.Context(), args, io.Discard, io.Discard)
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
	err := client.BackupCommand(t.Context(), []string{"--allow-tls12=yes"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "allow-tls12") || !strings.Contains(err.Error(), "bool") {
		t.Fatalf("want invalid boolean flag error, got %v", err)
	}
}

func TestHealthProbeTLS13(t *testing.T) {
	t.Parallel()
	srv := legacyServer(t)
	err := client.RunHealth(
		t.Context(),
		[]string{"--listen", srv.Listener.Addr().String(), "--tls-cert", "cert.pem"},
		io.Discard,
		io.Discard,
	)
	if err == nil || !errors.Is(err, client.ErrHealthFailed) || !strings.Contains(err.Error(), "protocol version") {
		t.Fatalf("want probe version failure, got %v", err)
	}
}
