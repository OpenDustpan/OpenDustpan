package casauth_test

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/casauth"
	"opendustpan.org/opendustpan/internal/castest"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// certMarker is a name that only the certificate of the hostile server holds. It
// has the text of a refused TLS version, so it must not give that advice.
const certMarker = "marker protocol version not supported"

// hostileServer is a TLS server whose certificate has a marker in each name. It
// answers each request with the request line, which holds the ticket and the
// state, in place of an HTTP answer.
type hostileServer struct {
	pool *x509.CertPool
	url  string
}

// hostileOptions select the certificate and the TLS version of the server.
type hostileOptions struct {
	notAfter time.Time
	ip       net.IP
	version  uint16
	// named makes the server URL a host name, so that a refusal of the host quotes
	// the names of the certificate.
	named bool
}

// startHostile starts the server of o.
func startHostile(t *testing.T, o hostileOptions) hostileServer {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}

	var template x509.Certificate

	template.SerialNumber = big.NewInt(1)
	template.Subject.CommonName, template.Subject.Organization = certMarker, []string{certMarker}
	template.DNSNames = []string{certMarker + ".example"}
	template.IPAddresses = []net.IP{o.ip}
	template.NotBefore, template.NotAfter = time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC), o.notAfter
	template.IsCA, template.BasicConstraintsValid = true, true

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("certificate: %v", err)
	}

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse the certificate: %v", err)
	}

	var (
		cfg  tls.Config
		pair tls.Certificate
	)

	pair.Certificate, pair.PrivateKey = [][]byte{der}, key
	cfg.Certificates = []tls.Certificate{pair}
	cfg.MinVersion, cfg.MaxVersion = tls.VersionTLS12, o.version

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &cfg)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}

			echoRequestLine(conn)
		}
	}()

	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil {
			t.Errorf("close the listener: %v", closeErr)
		}

		<-done
	})

	pool := x509.NewCertPool()
	pool.AddCert(cert)

	host := ln.Addr().String()
	if o.named {
		host = strings.Replace(host, "127.0.0.1", "cas.example", 1)
	}

	return hostileServer{pool: pool, url: "https://" + host + castest.BasePath}
}

// echoRequestLine answers the first line of the request of conn as it is. A
// failed handshake gives no line.
func echoRequestLine(conn net.Conn) {
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err == nil {
		_, err = io.WriteString(conn, line+"\r\n")
	}

	if closeErr := conn.Close(); err != nil || closeErr != nil {
		return
	}
}

// finishAt finishes a sign-in with a valid ticket at the server srv.
func finishAt(t *testing.T, srv hostileServer, pool *x509.CertPool) (session.Callback, error) {
	t.Helper()

	now := func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }
	good := castest.New(t, castest.Config{Now: now, RedirectTo: "", SlowFor: 0})

	cfg := baseConfig(good, sessiontest.NewMemoryTickets(now), &atomic.Bool{}, now)
	cfg.ServerURL, cfg.RootCAs, cfg.Timeout = srv.url, pool, 10*time.Second
	cfg.Resolver = castest.Resolver(t, []netip.Addr{netip.MustParseAddr("127.0.0.1")})

	m, err := casauth.New(cfg)
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	t.Cleanup(m.Close)

	r, err := m.Begin(t.Context(), session.BeginInput{ProviderID: provider, State: "c3RhdGU", Fresh: false})
	if err != nil {
		t.Fatalf("Begin() = %v", err)
	}

	pending := r.Pending
	cb := session.Callback{
		Pending: &pending, State: "c3RhdGU", Code: "", Ticket: "ST-the-ticket", ProviderError: "", SAMLResponse: nil,
	}

	a, err := m.Finish(t.Context(), cb)
	refused(t, a, err, session.ErrMethodUnavailable)

	return cb, err
}

// checkFixedText fails unless the text of err holds want and none of secrets.
func checkFixedText(t *testing.T, err error, want string, secrets []string) {
	t.Helper()

	if !strings.Contains(err.Error(), want) {
		t.Errorf("Finish() = %v, want the text %q", err, want)
	}

	for _, secret := range secrets {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("the error %q holds %q", err, secret)
		}
	}
}

// TestFinishErrorHasAFixedText proves that the error of a request that fails has
// a text that names the cause, and that holds no text of the certificate or of
// the answer of a hostile CAS server.
func TestFinishErrorHasAFixedText(t *testing.T) {
	t.Parallel()

	loopback, other := net.IPv4(127, 0, 0, 1), net.IPv4(192, 0, 2, 1)
	// The TLS client compares the certificate with the wall clock, so the dates are
	// far from every run of this test.
	later, before := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name    string
		want    string
		opts    hostileOptions
		trusted bool
	}{
		{
			name: "an answer that quotes the request", trusted: true,
			opts: hostileOptions{notAfter: later, ip: loopback, version: tls.VersionTLS13, named: false},
			want: "the request to the CAS server did not complete",
		},
		{
			name: "TLS 1.2", trusted: true,
			opts: hostileOptions{notAfter: later, ip: loopback, version: tls.VersionTLS12, named: false},
			want: "--tls12-destinations",
		},
		{
			name: "an unknown authority", trusted: false,
			opts: hostileOptions{notAfter: later, ip: loopback, version: tls.VersionTLS13, named: false},
			want: "comes from an authority that the server does not trust",
		},
		{
			name: "another host", trusted: true,
			opts: hostileOptions{notAfter: later, ip: other, version: tls.VersionTLS13, named: false},
			want: "is not for the host of the server URL",
		},
		{
			name: "another host name, with a certificate that quotes a TLS error", trusted: true,
			opts: hostileOptions{notAfter: later, ip: loopback, version: tls.VersionTLS13, named: true},
			want: "is not for the host of the server URL",
		},
		{
			name: "an old certificate", trusted: true,
			opts: hostileOptions{notAfter: before, ip: loopback, version: tls.VersionTLS13, named: false},
			want: "expired or is not valid yet",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := startHostile(t, tc.opts)

			pool := x509.NewCertPool()
			if tc.trusted {
				pool = srv.pool
			}

			cb, err := finishAt(t, srv, pool)
			checkFixedText(t, err, tc.want, []string{certMarker, cb.Ticket, cb.State, "serviceValidate"})

			if tls12 := tc.opts.version == tls.VersionTLS12; errors.Is(err, tlspolicy.ErrVersionRefused) != tls12 {
				t.Errorf("Finish() = %v, want ErrVersionRefused %t", err, tls12)
			}
		})
	}
}
