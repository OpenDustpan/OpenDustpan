package runnerproxysvc

import (
	"io"
	"io/fs"
	"net"
	"time"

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

// SafePathWithBrokenCanon returns the logged form of path when the canonical
// check accepts each path as it is, so that a test reaches the byte check of
// the path alone.
func SafePathWithBrokenCanon(path string) string {
	return safePathWith(path, func(p string) (string, bool) { return p, true })
}

// NewProxyServerForTest calls the constructor of the Server, to test its
// checks of the guard and of the job log.
func NewProxyServerForTest(g Guard, b *BlockedLog) (*Server, error) {
	var pc proxy.Config

	return newProxyServer(g, &pc, b, nil)
}

// MaxSessionConnsForTest is the limit that Serve uses.
const MaxSessionConnsForTest = maxSessionConns

// NewSessionListenerForTest returns the listener that Serve puts on l, with
// limit slots and no idle limit that a test reaches.
func NewSessionListenerForTest(l net.Listener, limit int) net.Listener {
	return newSessionListener(l, nil, nil, limit, time.Hour)
}

// NewIdleListenerForTest returns the listener that Serve puts on l, with one
// slot, the credential and the idle limit idle.
func NewIdleListenerForTest(l net.Listener, credential string, idle time.Duration) net.Listener {
	return newSessionListener(l, sessionValue(credential), nil, 1, idle)
}

// ParentProblemForTest is the check of the mode and the owner of a parent of
// the socket directory.
func ParentProblemForTest(mode fs.FileMode, uid, self int) string {
	return parentProblem(mode, uid, self)
}
