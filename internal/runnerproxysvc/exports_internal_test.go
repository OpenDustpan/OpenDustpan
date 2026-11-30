package runnerproxysvc

import "opendustpan.org/opendustpan/pkg/launcher/proxy"

// WithLoopbackForTests lets the loopback addresses pass the outbound guard of
// the job proxy that New builds from cfg, so that a test can use a server on
// the local host. No other code can set it.
func WithLoopbackForTests(cfg *Config) { cfg.loopbackForTests = true }

// NewProxyServerForTest calls the constructor of the Server, to test its
// checks of the guard and of the job log.
func NewProxyServerForTest(g Guard, b *BlockedLog) (*Server, error) {
	var pc proxy.Config

	return newProxyServer(g, &pc, b, nil)
}
