// Package callerrortest is a table of hostile HTTP peers. Each peer puts a secret
// where net/http, crypto/x509 or url.Error quotes it. An HTTP client that calls a
// server with a secret in the request or in the answer runs it:
//
//	func TestCallErrors(t *testing.T) {
//		t.Parallel()
//		callerrortest.Run(t, func(t *testing.T, peer *callerrortest.Peer) string {
//			_, err := newMyClient(peer.URL, peer.Roots).Token(t.Context())
//			return fmt.Sprint(err)
//		})
//	}
package callerrortest

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Peer is a server that answers each request with the bytes of a case.
type Peer struct {
	// URL is the https URL of the peer, with no path.
	URL string
	// Roots holds the certificate of the peer.
	Roots *x509.CertPool
	// Secret is in the answer or in the certificate. A client that sends a secret
	// in a URL can put this one there.
	Secret string
}

// Case is one hostile peer.
type Case struct {
	Name string
	// Answer returns the bytes after a request. The peer then closes the
	// connection. An empty text means that the certificate is hostile and not the
	// answer.
	Answer func(secret string) string
	// Quoted reports that a plain http.Client puts a part of the secret into its
	// error.
	Quoted bool
	// Redirects reports an answer that is a correct redirect. A client that
	// follows no redirect and gives the answer to its caller sees no failure.
	Redirects bool
	kind      kind
}

// kind is the way in which a peer speaks.
type kind int

const (
	// answers speaks TLS with a correct certificate.
	answers kind = iota
	// noTLS sends the answer with no TLS.
	noTLS
	// otherName has a certificate for a name that is the secret.
	otherName
)

// Cases returns the hostile peers.
func Cases() []Case {
	raw := func(before, after string) func(string) string {
		return func(secret string) string { return before + secret + after }
	}

	return []Case{
		{"no status line", raw(`{"token":"`, "\"}\r\n\r\n"), true, false, answers},
		{"protocol version", raw("HTTP/", " 200 OK\r\n\r\n"), true, false, answers},
		{"status code", raw("HTTP/1.1 ", " OK\r\n\r\n"), true, false, answers},
		{"broken header line with a part of the secret", func(secret string) string {
			return "HTTP/1.1 200 OK\r\n" + secret[:len(secret)-4] + "\r\n\r\n"
		}, true, false, answers},
		{"Content-Length", raw("HTTP/1.1 200 OK\r\nContent-Length: ", "\r\n\r\n"), true, false, answers},
		{"Transfer-Encoding", raw("HTTP/1.1 200 OK\r\nTransfer-Encoding: ", "\r\n\r\n"), true, false, answers},
		{
			"redirect",
			raw("HTTP/1.1 307 Temporary\r\nLocation: https://127.0.0.1:1/?token=", "\r\n\r\n"),
			true,
			true,
			answers,
		},
		{
			"redirect that is no URL",
			raw("HTTP/1.1 307 Temporary\r\nLocation: http://[", "\r\n\r\n"),
			true,
			true,
			answers,
		},
		{
			"broken chunk", raw("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n", "\r\n"),
			false, false, answers,
		},
		{"cut-off body", raw("HTTP/1.1 200 OK\r\nContent-Length: 4096\r\n\r\n", ""), false, false, answers},
		{"no TLS", raw("", "\r\n\r\n"), false, false, noTLS},
		{"certificate for another name", func(string) string { return "" }, true, false, otherName},
	}
}

// Run starts each peer and gives it to call. call sends one request, which must
// fail, and returns each text that the client makes of the failure, for example
// its error and its log. The text must hold no part of the secret.
func Run(t *testing.T, call func(t *testing.T, peer *Peer) string) {
	t.Helper()

	for _, c := range Cases() {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()

			peer := c.Start(t)

			switch text := call(t, peer); {
			case text == "":
				t.Error("the client gives no text for a call that fails")
			case Holds(text, peer.Secret):
				t.Errorf("the text holds a part of the secret: %s", text)
			default:
			}
		})
	}
}

// part is the length of the shortest part of a secret that Holds finds.
const part = 8

// Holds reports whether text holds a part of secret, in upper or lower case.
func Holds(text, secret string) bool {
	text, secret = strings.ToLower(text), strings.ToLower(secret)

	for i := range len(secret) - part + 1 {
		if strings.Contains(text, secret[i:i+part]) {
			return true
		}
	}

	return false
}

// Start starts the peer of c. It stops at the end of t.
func (c Case) Start(t *testing.T) *Peer {
	t.Helper()

	secret := rand.Text()

	// The certificate of httptest is for 127.0.0.1.
	known := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(known.Close)

	certs, leaf := known.TLS.Certificates, known.Certificate()
	if c.kind == otherName {
		certs, leaf = certificateFor(t, secret+".example.com")
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	if c.kind != noTLS {
		ln = tls.NewListener(ln, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: certs})
	}

	served := make(chan struct{})

	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil {
			t.Errorf("close the listener: %v", closeErr)
		}

		<-served
	})

	go func() {
		defer close(served)

		serve(ln, c.Answer(secret), c.kind)
	}()

	roots := x509.NewCertPool()
	roots.AddCert(leaf)

	host := ln.Addr().String()
	if c.kind == otherName {
		// crypto/x509 names the certificate in its error for a host name only.
		host = strings.Replace(host, "127.0.0.1", "localhost", 1)
	}

	return &Peer{URL: "https://" + host, Roots: roots, Secret: secret}
}

// serve answers one request of each connection until ln closes. A peer of the kind
// noTLS does not wait for the request.
func serve(ln net.Listener, answer string, speaks kind) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}

		serveConn(conn, answer, speaks)
	}
}

// serveConn sends answer and closes conn. A failure means that the client closed
// the connection first.
func serveConn(conn net.Conn, answer string, speaks kind) {
	defer func() {
		if err := conn.Close(); err != nil {
			return
		}
	}()

	if speaks != noTLS {
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}

		if _, err = io.Copy(io.Discard, req.Body); err != nil {
			return
		}
	}

	if _, err := io.WriteString(conn, answer); err != nil {
		return
	}
}

// certificateFor returns a certificate for name that signs itself.
func certificateFor(t *testing.T, name string) ([]tls.Certificate, *x509.Certificate) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("make a key: %v", err)
	}

	var template x509.Certificate

	template.SerialNumber = big.NewInt(1)
	template.Subject.CommonName = name
	template.DNSNames = []string{name}
	template.NotBefore = time.Date(2020, time.January, 1, 0, 0, 0, 0, time.UTC)
	template.NotAfter = time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
	template.IsCA = true
	template.BasicConstraintsValid = true

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, key.Public(), key)
	if err != nil {
		t.Fatalf("make a certificate: %v", err)
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("read the certificate: %v", err)
	}

	var cert tls.Certificate

	cert.Certificate, cert.PrivateKey, cert.Leaf = [][]byte{der}, key, leaf

	return []tls.Certificate{cert}, leaf
}
