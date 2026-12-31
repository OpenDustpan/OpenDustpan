package runnerproxysvc

import (
	"io"
	"io/fs"
	"net"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

// WithLoopbackForTests lets the loopback addresses pass the outbound guard of
// the job proxy that New builds from cfg, so that a test can use a server on
// the local host. No other code can set it.
func WithLoopbackForTests(cfg *Config) { cfg.loopbackForTests = true }

// WithRecordBufferForTests sets the record buffer of the job proxies that c
// starts, so that a test fills it with few requests.
func WithRecordBufferForTests(c *Coordinator, n int) *Coordinator {
	c.recordBufferForTests = n

	return c
}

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

// SinkForTest is a sink of the records.
type SinkForTest func(recs []proxy.Record) error

// NewServerSinkForTest returns the sink that sends the records to the server.
func NewServerSinkForTest(t *testing.T, log io.Writer, sender RecordSender) SinkForTest {
	t.Helper()

	blocked, err := NewBlockedLog(log)
	if err != nil {
		t.Fatal(err)
	}

	return (&serverSink{blocked: blocked, sender: sender, seq: 0}).Write
}

// StoppedForTest tells the sink that sends the records to the server that err stopped it.
func StoppedForTest(log io.Writer, err error) error {
	blocked, berr := NewBlockedLog(log)
	if berr != nil {
		return berr
	}

	return (&serverSink{blocked: blocked, sender: nil, seq: 0}).Stopped(err)
}

// NewLogSinkForTest returns the sink that writes the blocked lines.
func NewLogSinkForTest(t *testing.T, log io.Writer) SinkForTest {
	t.Helper()

	blocked, err := NewBlockedLog(log)
	if err != nil {
		t.Fatal(err)
	}

	return (&logSink{blocked: blocked, logged: 0}).Write
}

// RecordsRefusedForTest writes the line for the refused records to a job log that
// is at its limit of lines.
func RecordsRefusedForTest(w io.Writer, code string) error {
	b, err := blockedLogWithLimit(w, 0)
	if err != nil {
		return err
	}

	return b.recordsRefused(code)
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

// QuietForTest returns the number of the connections with no request of l, a listener of
// NewSessionListenerForTest.
func QuietForTest(l net.Listener) int {
	sl, ok := l.(*sessionListener)
	if !ok {
		return -1
	}

	sl.quiet.mu.Lock()
	defer sl.quiet.mu.Unlock()

	return len(sl.quiet.at)
}
