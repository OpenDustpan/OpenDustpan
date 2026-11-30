package runnerproxysvc

import (
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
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
	mu sync.Mutex
	w  io.Writer
}

// NewBlockedLog returns a BlockedLog that writes to w. It returns ErrNoLog
// for a nil w: a refusal that nobody can read is not a refusal that the
// operator can explain.
func NewBlockedLog(w io.Writer) (*BlockedLog, error) {
	if w == nil {
		return nil, ErrNoLog
	}

	return &BlockedLog{mu: sync.Mutex{}, w: w}, nil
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

	if _, err := io.WriteString(b.w, line); err != nil {
		return fmt.Errorf("write the blocked line: %w", err)
	}

	return nil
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

	return blockedPrefix + safeMethod(rec.Method) + " " + safeHost(rec.Host) + safePath(rec.Path) +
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

// safeHost returns host when it is a lowercase DNS name.
func safeHost(host string) string {
	if host == "" || len(host) > maxHostBytes {
		return unknownPart
	}

	if _, err := netip.ParseAddr(host); err == nil {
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

// safePath returns path when it is canonical and short, and "" otherwise. A
// path that is not canonical is never written, in any form.
func safePath(path string) string {
	if path == "" || len(path) > maxLoggedPath {
		return ""
	}

	canonical, ok := jobproxy.CanonicalPath(path)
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

// knownReasons are the fixed reasons that a blocked line may carry.
func knownReasons() []proxy.Reason {
	return []proxy.Reason{
		proxy.ReasonBadTarget, proxy.ReasonBadRequest, proxy.ReasonNoRuleHost, proxy.ReasonNoRuleMatched,
		proxy.ReasonPathNotCanonical, proxy.ReasonAuthOverHTTP, proxy.ReasonHostMismatch,
		proxy.ReasonModeNotAllowed, proxy.ReasonGuardRefused, proxy.ReasonResolveFailed,
		proxy.ReasonDialFailed, proxy.ReasonUpstreamFailed, proxy.ReasonAuthUnavailable,
		proxy.ReasonAuthInResponse, proxy.ReasonEncodedResponse, proxy.ReasonBodyTooLarge,
		proxy.ReasonTooBusy, proxy.ReasonTimeout,
	}
}

// safeReason returns reason when it is in the fixed list.
func safeReason(reason proxy.Reason) string {
	if slices.Contains(knownReasons(), reason) {
		return string(reason)
	}

	return unknownReason
}
