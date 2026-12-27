package runnerproxysvc

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"

	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

// ErrNoLog is the error for a job proxy that has no job log to write to.
var ErrNoLog = errors.New("the job proxy has no job log")

// Limits of the parts of a blocked line.
const (
	blockedPrefix   = "blocked by the job proxy: "
	maxMethodBytes  = 16
	maxCodeBytes    = 32
	maxHostBytes    = jobproxy.MaxHostBytes
	maxLoggedPath   = 2048
	unknownPart     = "-"
	unknownReason   = "unknown"
	reasonSeparator = ": "
)

// BlockedLog writes the blocked line of each refused request to the job log.
// It is the record sink of the job proxy. It writes the host and the canonical
// path of the request and one fixed reason. It never writes a header, a body,
// a query value or a credential, because the record of the job proxy holds
// none of them, and it checks each part again before it writes.
type BlockedLog struct {
	mu         sync.Mutex
	w          io.Writer
	limit      int
	written    int
	summarized bool
}

// MaxBlockedLines is the number of blocked lines that one job proxy writes to
// the job log. The next refusals write the one line LimitLine.
const MaxBlockedLines = 1000

// LimitLine is the one summary line that the job proxy writes when it reaches
// MaxBlockedLines. It is a fixed text.
const LimitLine = blockedPrefix + "limit reached\n"

// NewBlockedLog returns a BlockedLog that writes to w. It returns ErrNoLog
// for a nil w: a refusal that nobody can read is not a refusal that the
// operator can explain.
func NewBlockedLog(w io.Writer) (*BlockedLog, error) {
	return blockedLogWithLimit(w, MaxBlockedLines)
}

// blockedLogWithLimit is NewBlockedLog with the limit of lines as a parameter,
// so that a test needs few refusals to reach it.
func blockedLogWithLimit(w io.Writer, limit int) (*BlockedLog, error) {
	if w == nil {
		return nil, ErrNoLog
	}

	return &BlockedLog{mu: sync.Mutex{}, w: w, limit: limit, written: 0, summarized: false}, nil
}

// Write writes the blocked line of rec. A record of a request that passed
// writes nothing. It returns an error when the job log does not take the line,
// so that the job proxy keeps the record and tries again.
func (b *BlockedLog) Write(rec proxy.Record) error {
	line, ok := BlockedLine(rec)
	if !ok {
		return nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	// Limit of the effect: a job that makes many refused requests cannot fill
	// the job log. After the limit, one fixed summary line is written and the
	// next lines are dropped.
	if b.written >= b.limit {
		if b.summarized {
			return nil
		}

		if _, err := io.WriteString(b.w, LimitLine); err != nil {
			return fmt.Errorf("write the blocked line: %w", err)
		}

		b.summarized = true

		return nil
	}

	if _, err := io.WriteString(b.w, line); err != nil {
		return fmt.Errorf("write the blocked line: %w", err)
	}

	b.written++

	return nil
}

// recordsRefused writes the line that tells why the server takes no more records.
// The code is a code of the runner protocol. The line does not count for the limit
// of lines: the job proxy writes it one time, and a step that made many refused
// requests must not hide it.
func (b *BlockedLog) recordsRefused(code string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	line := blockedPrefix + unknownPart + " " + unknownPart + reasonSeparator +
		string(proxy.ReasonRecordsUnavailable) + reasonSeparator + safeCode(code) + "\n"

	if _, err := io.WriteString(b.w, line); err != nil {
		return fmt.Errorf("write the line for the refused records: %w", err)
	}

	return nil
}

// safeCode returns code when it is lowercase letters and hyphens, so that no text
// of an answer reaches the job log.
func safeCode(code string) string {
	if code == "" || len(code) > maxCodeBytes {
		return unknownReason
	}

	for i := range len(code) {
		if (code[i] < 'a' || code[i] > 'z') && code[i] != '-' {
			return unknownReason
		}
	}

	return code
}

// BlockedLine returns the line for a refused or failed request, with the
// final line feed, and true. It returns false for a record with no reason.
//
// The line is "blocked by the job proxy: METHOD HOSTPATH: REASON". Each part
// has its own allowlist. A part that fails its list becomes "-" (the reason
// becomes "unknown"), so that no line break, no raw non-canonical path and no
// text of a library error reaches the job log.
//
// Defense in depth: the job proxy writes only canonical paths and fixed
// reasons into its records already; this function checks them again so that a
// new caller of the sink cannot write a forged line.
func BlockedLine(rec proxy.Record) (string, bool) {
	if rec.Reason == proxy.ReasonNone {
		return "", false
	}

	return blockedPrefix + safeMethod(rec.Method) + " " + recordHost(rec) + safePath(rec.Path) +
		reasonSeparator + safeReason(rec.Reason) + "\n", true
}

// safeMethod returns method when it is one to 16 upper case letters.
func safeMethod(method string) string {
	if method == "" || len(method) > maxMethodBytes {
		return unknownPart
	}

	for i := range len(method) {
		if method[i] < 'A' || method[i] > 'Z' {
			return unknownPart
		}
	}

	return method
}

// recordHost checks the rule port separately on a TLS version refusal.
func recordHost(rec proxy.Record) string {
	if rec.Reason != proxy.ReasonTLSVersion {
		return safeHost(rec.Host)
	}
	host, port, err := net.SplitHostPort(rec.Host)
	if err != nil || safeHost(host) == unknownPart {
		return unknownPart
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
		return unknownPart
	}
	return net.JoinHostPort(host, port)
}

// safeHost returns host when it is a lowercase DNS name.
func safeHost(host string) string {
	if host == "" || len(host) > maxHostBytes {
		return unknownPart
	}

	if _, err := netip.ParseAddr(host); err == nil {
		// netip.ParseAddr accepts any text as an IPv6 zone, with CR, LF and
		// other control bytes. A host with such a byte is refused, not cleaned.
		// Defense in depth: this check does not rely on the target parser of
		// the core, which fills the record, or on the writer of the job log.
		if !printableHost(host) {
			return unknownPart
		}

		return host
	}

	for i := range len(host) {
		c := host[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '.' {
			return unknownPart
		}
	}

	return host
}

// printableHost reports whether host holds only printable ASCII with no space.
func printableHost(host string) bool {
	for i := range len(host) {
		if host[i] <= ' ' || host[i] >= 0x7f {
			return false
		}
	}

	return true
}

// safePath returns path when it is canonical and short, and "" otherwise. A
// path that is not canonical is never written, in any form.
func safePath(path string) string {
	return safePathWith(path, jobproxy.CanonicalPath)
}

// safePathWith is safePath with the canonical form from canon. Only the tests
// give another canon, to send a path to the byte check as if canon failed.
func safePathWith(path string, canon func(string) (string, bool)) string {
	if path == "" || len(path) > maxLoggedPath {
		return ""
	}

	canonical, ok := canon(path)
	if !ok || canonical != path {
		return ""
	}

	// Defense in depth: CanonicalPath allows only unreserved and encoded
	// bytes; this loop refuses each byte outside printable ASCII, so that a
	// change in that function cannot let a line break through.
	for i := range len(path) {
		if path[i] <= ' ' || path[i] >= 0x7f {
			return ""
		}
	}

	return path
}

// knownReasons are the fixed reasons that a blocked line may carry: the reasons of the
// proxy and of the coordinator, and each code of openReasons.
func knownReasons() []proxy.Reason {
	fixed := []proxy.Reason{
		proxy.ReasonBadTarget,
		proxy.ReasonBadRequest,
		proxy.ReasonNoRuleHost,
		proxy.ReasonNoRuleMatched,
		proxy.ReasonPathNotCanonical,
		proxy.ReasonAuthOverHTTP,
		proxy.ReasonHostMismatch,
		proxy.ReasonModeNotAllowed,
		proxy.ReasonGuardRefused,
		proxy.ReasonResolveFailed,
		proxy.ReasonDialFailed,
		proxy.ReasonTLSVersion,
		proxy.ReasonUpstreamFailed,
		proxy.ReasonAuthUnavailable,
		proxy.ReasonAuthInResponse,
		proxy.ReasonEncodedResponse,
		proxy.ReasonBodyTooLarge,
		proxy.ReasonTooBusy,
		proxy.ReasonTimeout,
		proxy.ReasonRecordsUnavailable,
		ReasonSessionRefused,
		ReasonStartFailed,
		ReasonProxyLost,
		ReasonUnavailable,
	}

	codes := openReasons()
	known := append(make([]proxy.Reason, 0, len(fixed)+len(codes)), fixed...)

	for _, code := range codes {
		known = append(known, proxy.Reason(code))
	}

	return known
}

// safeReason returns reason when it is in the fixed list.
func safeReason(reason proxy.Reason) string {
	if slices.Contains(knownReasons(), reason) {
		return string(reason)
	}

	return unknownReason
}
