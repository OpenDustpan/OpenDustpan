//go:build e2e

package webhook

import (
	"crypto/x509"
	"time"

	"opendustpan.org/opendustpan/internal/notify/post"
)

// NewLoopback returns a Sender that sends every request to the TLS receiver at
// addr through post.LoopbackClient. It keeps the signature, the URL check, the
// host check, the port check, the redirect policy and the timeout of the
// production sender. Only the end-to-end suite can call it: the file has the
// build tag e2e.
func NewLoopback(addr string, roots *x509.CertPool, serverName string) *Sender {
	return newSender(post.LoopbackClient(addr, roots, serverName), time.Now)
}
