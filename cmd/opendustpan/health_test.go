package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runHealthCommand runs `health` with args and answers its stdout and
// error. A nil error means exit code 0, a non-nil error exit code 1.
func runHealthCommand(t *testing.T, args ...string) (string, error) {
	t.Helper()

	var stdout, stderr bytes.Buffer

	err := run(t.Context(), append([]string{"health"}, args...), &stdout, &stderr)

	return stdout.String(), err
}

// healthListenOf answers the host:port of server for a --listen flag.
func healthListenOf(t *testing.T, url string) string {
	t.Helper()

	for _, scheme := range []string{"http://", "https://"} {
		if rest, ok := strings.CutPrefix(url, scheme); ok {
			return rest
		}
	}

	t.Fatalf("server URL %q has no http scheme", url)

	return ""
}

// startHealthServer runs serve with args until it logs "listening" and
// answers the bound host:port with a stop function that ends the server
// and waits for it, so the health tests probe a running server with no
// leaked goroutine. Callers pass --listen 127.0.0.1:0 and probe the
// returned address: serve binds and reports the port it holds, so no test
// closes a listener and binds its port again.
func startHealthServer(t *testing.T, args ...string) (string, func()) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())

	var logs lockedBuffer

	// The answer of a probe names only the check that failed. The log shows
	// what the server did, and the reason of a failed chain gate check.
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("server log:\n%s", logs.String())
		}
	})

	done := make(chan error, 1)

	go func() {
		done <- serve(ctx, args, &logs)
	}()

	var addr string

	waitForServe(t, &logs, done, func(text string) bool {
		var ok bool

		addr, ok = listeningAddrFromLogs(text)

		return ok
	})

	return addr, func() {
		cancel()

		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	}
}

// listeningAddrFromLogs answers the bound host:port in the listening log
// line the server writes after it binds. It reads the addr value of the
// JSON or text log, so a server on :0 reports the port it holds.
func listeningAddrFromLogs(logs string) (string, bool) {
	if addr, ok := listeningAddrJSON(logs); ok {
		return addr, true
	}

	return listeningAddrText(logs)
}

// listeningAddrJSON answers the addr value of a JSON listening line.
func listeningAddrJSON(logs string) (string, bool) {
	const prefix = `"addr":"`

	_, after, found := strings.Cut(logs, prefix)
	if !found {
		return "", false
	}

	addr, _, found := strings.Cut(after, `"`)

	if !found || addr == "" {
		return "", false
	}

	if _, _, err := net.SplitHostPort(addr); err != nil {
		return "", false
	}

	return addr, true
}

// listeningAddrText answers the addr value of a text listening line.
func listeningAddrText(logs string) (string, bool) {
	const prefix = "addr="

	_, after, found := strings.Cut(logs, prefix)
	if !found {
		return "", false
	}

	rest := strings.TrimSpace(after)
	if rest == "" {
		return "", false
	}

	addr, _, _ := strings.Cut(rest, " ")

	if _, _, err := net.SplitHostPort(addr); err != nil {
		return "", false
	}

	return addr, true
}

// writeHealthCertificate generates a self-signed certificate for
// localhost and writes it to certPath and keyPath, so a test serves TLS
// as the smoke test does with its generated certificate.
func writeHealthCertificate(t *testing.T, certPath, keyPath string) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatalf("generate serial: %v", err)
	}

	//nolint:exhaustruct_v5 // A test certificate sets only identity and validity; the rest stays zero.
	template := x509.Certificate{
		SerialNumber: serial,
		//nolint:exhaustruct_v5 // The test subject needs only a common name.
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}

	//nolint:exhaustruct_v5 // A test PEM block carries no headers.
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})

	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}

	//nolint:exhaustruct_v5 // A test PEM block carries no headers.
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}

	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
}

func TestHealthURL(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		listen  string
		tlsCert string
		want    string
	}{
		{"bare port probes HTTP on loopback", ":8080", "", "http://127.0.0.1:8080/health/ready"},
		{"wildcard probes loopback", "0.0.0.0:8080", "", "http://127.0.0.1:8080/health/ready"},
		{"IPv6 wildcard probes loopback", "[::]:8080", "", "http://127.0.0.1:8080/health/ready"},
		{"loopback stays", "127.0.0.1:8080", "", "http://127.0.0.1:8080/health/ready"},
		{"hostname stays", "localhost:8080", "", "http://localhost:8080/health/ready"},
		{"certificate selects HTTPS", ":8080", "/certs/cert.pem", "https://127.0.0.1:8080/health/ready"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := healthURL(tc.listen, tc.tlsCert)
			if err != nil {
				t.Fatalf("health URL of %q: %v", tc.listen, err)
			}

			if got != tc.want {
				t.Fatalf("health URL of %q = %q, want %q", tc.listen, got, tc.want)
			}
		})
	}

	t.Run("bad address names the setting", func(t *testing.T) {
		t.Parallel()

		_, err := healthURL("not-an-address", "")
		if !errors.Is(err, errHealthFailed) {
			t.Fatalf("health URL of a bad address: err = %v, want ErrHealthFailed", err)
		}

		if !strings.Contains(err.Error(), "DUSTPAN_LISTEN") {
			t.Fatalf("health URL error = %q, want it to name DUSTPAN_LISTEN", err)
		}
	})
}

func TestHealthFlagDefaults(t *testing.T) {
	t.Parallel()

	var f healthFlags

	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	f.Register(fs)

	if err := fs.Parse(nil); err != nil {
		t.Fatalf("parse defaults: %v", err)
	}

	if f.Listen != ":8080" {
		t.Fatalf("listen = %q, want :8080 as serve uses", f.Listen)
	}

	if f.TLSCert != "" {
		t.Fatalf("tls-cert = %q, want empty for plain HTTP", f.TLSCert)
	}
}

func TestHealthProbe(t *testing.T) {
	t.Parallel()

	t.Run("ready answers ready", func(t *testing.T) {
		t.Parallel()
		checkHealthReady(t)
	})

	t.Run("created counts as ready", func(t *testing.T) {
		t.Parallel()
		checkHealthCreated(t)
	})

	t.Run("unavailable names the status and the checks", func(t *testing.T) {
		t.Parallel()
		checkHealthUnavailable(t)
	})

	t.Run("no server names the setting", func(t *testing.T) {
		t.Parallel()
		checkHealthNoServer(t)
	})

	t.Run("positional argument is usage", func(t *testing.T) {
		t.Parallel()
		checkHealthPositionalArg(t)
	})
}

// checkHealthReady proves health prints ready and exits 0 on a 200
// answer from /health/ready.
func checkHealthReady(t *testing.T) {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health/ready" {
			w.WriteHeader(http.StatusNotFound)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		if _, err := io.WriteString(w, `{"status":"ok"}`); err != nil {
			t.Errorf("write ready body: %v", err)
		}
	}))
	t.Cleanup(server.Close)

	out, err := runHealthCommand(t, "--listen", healthListenOf(t, server.URL))
	if err != nil {
		t.Fatalf("health of a ready server: %v", err)
	}

	if strings.TrimSpace(out) != "ready" {
		t.Fatalf("health output = %q, want ready", out)
	}
}

// checkHealthCreated proves health exits 0 on each 2xx answer, not only
// on 200.
func checkHealthCreated(t *testing.T) {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)

	if _, err := runHealthCommand(t, "--listen", healthListenOf(t, server.URL)); err != nil {
		t.Fatalf("health of a 201 server: %v", err)
	}
}

// checkHealthUnavailable proves health exits 1 with ErrHealthNotReady on
// a 503 answer and names the status with the failed checks.
func checkHealthUnavailable(t *testing.T) {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)

		if _, err := io.WriteString(w, `{"status":"unavailable","failed":["store"]}`); err != nil {
			t.Errorf("write unavailable body: %v", err)
		}
	}))
	t.Cleanup(server.Close)

	_, err := runHealthCommand(t, "--listen", healthListenOf(t, server.URL))
	if err == nil || !errors.Is(err, errHealthNotReady) {
		t.Fatalf("health of an unavailable server: err = %v, want ErrHealthNotReady", err)
	}

	for _, want := range []string{"503", "store"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("health error = %q, want it to name %q", err, want)
		}
	}
}

// checkHealthNoServer proves health exits 1 with ErrHealthFailed when the
// listener answers no HTTP and names the listen setting. It holds a
// listener open that closes each connection at once, so no other process
// can take the port and change the failure.
func checkHealthNoServer(t *testing.T) {
	t.Helper()

	//nolint:exhaustruct_v5 // The test listens with defaults; only the address matters.
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil {
			t.Errorf("close listener: %v", closeErr)
		}
	})

	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}

			_ = conn.Close() //nolint:errcheck // The refusal closes each connection at once.
		}
	}()

	_, err = runHealthCommand(t, "--listen", ln.Addr().String())
	if err == nil || !errors.Is(err, errHealthFailed) {
		t.Fatalf("health without a server: err = %v, want ErrHealthFailed", err)
	}

	if !strings.Contains(err.Error(), "DUSTPAN_LISTEN") {
		t.Fatalf("health error = %q, want it to name DUSTPAN_LISTEN", err)
	}
}

// checkHealthPositionalArg proves health with a positional argument
// answers the usage error.
func checkHealthPositionalArg(t *testing.T) {
	t.Helper()

	_, err := runHealthCommand(t, "extra")
	if !errors.Is(err, errUsage) {
		t.Fatalf("health with a positional argument: err = %v, want the usage error", err)
	}
}

// TestHealthTLSFromEnv proves health reads the TLS server through the
// listen and certificate settings in the environment, with no flag.
func TestHealthTLSFromEnv(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	t.Setenv("DUSTPAN_LISTEN", healthListenOf(t, server.URL))
	t.Setenv("DUSTPAN_TLS_CERT", "test-cert.pem")

	out, err := runHealthCommand(t)
	if err != nil {
		t.Fatalf("health of a TLS server from the environment: %v", err)
	}

	if strings.TrimSpace(out) != "ready" {
		t.Fatalf("health output = %q, want ready", out)
	}
}

func TestHealthUsage(t *testing.T) {
	t.Parallel()

	if !strings.Contains(errUsage.Error(), "health") {
		t.Fatalf("usage = %q, want it to name health", errUsage.Error())
	}
}

//nolint:paralleltest // serve reads process environment, so this test sets it and runs its cases in order.
func TestHealthAgainstServer(t *testing.T) {
	healthReadyPlainServer(t)
	healthReadyTLSServer(t)
	healthTLSServerWithoutCert(t)
}

// healthWhenReady runs health as runHealthCommand does, and again while the
// server answers 503 or does not answer in time, for at most
// serveStartTimeout. A server opens many database connections right after its
// start, which needs much processor time. On a busy machine, the first
// readiness check can then pass its own limit of 2 seconds. Each other error
// ends the wait at once.
func healthWhenReady(t *testing.T, args ...string) (string, error) {
	t.Helper()

	timeout := time.NewTimer(serveStartTimeout)
	defer timeout.Stop()

	for {
		out, err := runHealthCommand(t, args...)
		if !notReadyYet(err) && !errors.Is(err, context.DeadlineExceeded) {
			return out, err
		}

		select {
		case <-timeout.C:
			return out, err
		case <-time.After(serveStartPoll):
		}
	}
}

// notReadyYet reports whether err is the 503 answer of a server that is not
// ready. errHealthNotReady stands for each answer that is no success, so the
// status decides.
func notReadyYet(err error) bool {
	return err != nil && errors.Is(err, errHealthNotReady) &&
		strings.Contains(err.Error(), fmt.Sprintf(" answered %d ", http.StatusServiceUnavailable))
}

// healthReadyPlainServer proves health exits 0 against a running server
// over plain HTTP.
func healthReadyPlainServer(t *testing.T) {
	t.Helper()

	setServeEnv(t, testKeyBase64())

	db := "sqlite:" + filepath.Join(t.TempDir(), "dustpan.db")

	addr, stop := startHealthServer(t, "--database", db, "--listen", "127.0.0.1:0")
	defer stop()

	out, err := healthWhenReady(t, "--listen", addr)
	if err != nil {
		t.Fatalf("health of a running server: %v", err)
	}

	if strings.TrimSpace(out) != "ready" {
		t.Fatalf("health output = %q, want ready", out)
	}
}

// healthReadyTLSServer proves health exits 0 against a running server
// over HTTPS with a self-signed certificate.
func healthReadyTLSServer(t *testing.T) {
	t.Helper()

	setServeEnv(t, testKeyBase64())

	dir := t.TempDir()
	cert := filepath.Join(dir, "cert.pem")
	key := filepath.Join(dir, "key.pem")
	writeHealthCertificate(t, cert, key)

	db := "sqlite:" + filepath.Join(dir, "dustpan.db")

	addr, stop := startHealthServer(
		t,
		"--database", db,
		"--listen", "127.0.0.1:0",
		"--tls-cert", cert,
		"--tls-key", key,
	)
	defer stop()

	out, err := healthWhenReady(t, "--listen", addr, "--tls-cert", cert)
	if err != nil {
		t.Fatalf("health of a running TLS server: %v", err)
	}

	if strings.TrimSpace(out) != "ready" {
		t.Fatalf("health output = %q, want ready", out)
	}
}

// healthTLSServerWithoutCert proves health exits 1 when it probes a TLS
// server over plain HTTP: the scheme must follow the TLS settings.
func healthTLSServerWithoutCert(t *testing.T) {
	t.Helper()

	setServeEnv(t, testKeyBase64())

	dir := t.TempDir()
	cert := filepath.Join(dir, "cert.pem")
	key := filepath.Join(dir, "key.pem")
	writeHealthCertificate(t, cert, key)

	db := "sqlite:" + filepath.Join(dir, "dustpan.db")

	addr, stop := startHealthServer(
		t,
		"--database", db,
		"--listen", "127.0.0.1:0",
		"--tls-cert", cert,
		"--tls-key", key,
	)
	defer stop()

	_, err := runHealthCommand(t, "--listen", addr)
	if err == nil {
		t.Fatal("health of a TLS server over plain HTTP succeeded, want an error")
	}
}

// TestHealthPlainProbeOfATLSServerNamesTheFlag proves that health against a
// TLS server with no --tls-cert names --tls-cert in its error.
func TestHealthPlainProbeOfATLSServerNamesTheFlag(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	_, err := runHealthCommand(t, "--listen", healthListenOf(t, server.URL))
	if err == nil || !strings.Contains(err.Error(), "--tls-cert") {
		t.Fatalf("health = %v, want an error that names --tls-cert", err)
	}
}
