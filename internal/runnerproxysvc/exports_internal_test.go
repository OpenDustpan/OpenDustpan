package runnerproxysvc

import (
	"io"

	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

// WithLoopbackForTests lets the loopback addresses pass the outbound guard of
// the job proxy that New builds from cfg, so that a test can use a server on
// the local host. No other code can set it.
func WithLoopbackForTests(cfg *Config) { cfg.loopbackForTests = true }

// ProxyForTest returns the job proxy of the phase, so that a test can stop it
// as a crash does.
func (p *Phase) ProxyForTest() *Server { return p.proxy }

// NewBlockedLogWithLimit returns a BlockedLog with a small limit of lines, so
// that a test needs few refusals to reach it.
func NewBlockedLogWithLimit(w io.Writer, limit int) (*BlockedLog, error) {
	return blockedLogWithLimit(w, limit)
}

// NewProxyServerForTest calls the constructor of the Server, to test its
// checks of the guard and of the job log.
func NewProxyServerForTest(g Guard, b *BlockedLog) (*Server, error) {
	var pc proxy.Config

	return newProxyServer(g, &pc, b, nil)
}
