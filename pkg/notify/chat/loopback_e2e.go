//go:build e2e

package chat

import (
	"crypto/x509"
	"time"

	"opendustpan.org/opendustpan/internal/notify/post"
)

// NewLoopback returns a Sender that sends every request to the TLS receiver at
// addr through post.LoopbackClient. It keeps the URL check, the host checks,
// the port check, the redirect policy, the timeout and the limits of the
// production sender. Only the end-to-end suite can call it: the file has the
// build tag e2e.
func NewLoopback(addr string, roots *x509.CertPool, serverName string, renderers []Renderer, opts ...Option) *Sender {
	s := assemble(post.LoopbackClient(addr, roots, serverName), time.Now, renderers)

	for _, o := range opts {
		o(s)
	}

	return s
}
