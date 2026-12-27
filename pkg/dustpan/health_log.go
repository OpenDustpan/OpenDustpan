package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The reasons of a failed readiness check in the log. A database that does
// not answer has the class of the store error as its reason.
const (
	pingReasonDeadline = "no answer in time"
	pingReasonReadOnly = "database refuses writes"
	pingReasonDown     = "database unavailable"
	pingReasonOther    = "check failed"
)

// hiddenPingError replaces an error text that can hold a credential.
const hiddenPingError = "(hidden: the text can hold a credential)"

// maxPingErrorBytes is the length of the longest error text in the log.
const maxPingErrorBytes = 512

// pingKey names one check of one component. Two components can run the same
// check, and one of them can pass while the other one fails.
type pingKey struct {
	component Component
	check     string
}

// pingLogInterval is the shortest time between two lines for one check. The
// probe is public, and a check at its limit can fail and pass in turn. Without
// this limit, a caller with many parallel probes could fill the log.
const pingLogInterval = 10 * time.Second

// pingNote is the last line of one check in the log: its reason, which is
// empty for a check that passed, and its time.
type pingNote struct {
	mu     sync.Mutex
	reason string
	at     time.Time
}

// due reports whether reason needs a line at now, and stores it if so. A
// change in the interval after the last line needs none: when it stays, the
// next probe after the interval gets the line. The caller holds mu.
func (n *pingNote) due(reason string, now time.Time) bool {
	if n.reason == reason || (!n.at.IsZero() && now.Sub(n.at) < pingLogInterval) {
		return false
	}

	n.reason, n.at = reason, now

	return true
}

// pingNotes keeps the last line of each readiness check, so that the log has a
// line for each change and not for each probe. The zero value is ready for use.
type pingNotes struct {
	mu   sync.Mutex
	last map[pingKey]*pingNote
}

// note returns the last line of the check key.
func (n *pingNotes) note(key pingKey) *pingNote {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.last == nil {
		n.last = make(map[pingKey]*pingNote)
	}

	if n.last[key] == nil {
		n.last[key] = new(pingNote)
	}

	return n.last[key]
}

// notePing logs the result of a readiness check when its reason differs from
// the last line. The answer of the probe is public and names the check only,
// so the log is the one place with the reason.
func (rd *readiness) notePing(ctx context.Context, key pingKey, err error) {
	reason := pingReason(err)
	note := rd.notes.note(key)

	// The lock also covers the write, so that the lines of parallel probes
	// have the order of their results. A probe does not wait for the write of
	// another one, because a log that hangs must not stop each probe. The next
	// probe writes a change that this one leaves out.
	if !note.mu.TryLock() {
		return
	}
	defer note.mu.Unlock()

	if !note.due(reason, time.Now()) {
		return
	}

	attrs := []slog.Attr{slog.String("check", key.check)}
	if key.component != "" {
		attrs = append(attrs, slog.String("component", string(key.component)))
	}

	if err == nil {
		rd.logger.LogAttrs(ctx, slog.LevelInfo, "readiness check passed", attrs...)

		return
	}

	attrs = append(attrs, slog.String("reason", reason), slog.String("error", pingErrorText(err)))
	rd.logger.LogAttrs(ctx, slog.LevelWarn, "readiness check failed", attrs...)
}

// pingReason returns fixed text for err, and nothing for a check that passed.
// The text of an error can differ for each probe, so it decides no change.
func pingReason(err error) string {
	if err == nil {
		return ""
	}

	if renamed, ok := errors.AsType[*renamedFailureError](err); ok && renamed != nil {
		return pingReasonReadOnly
	}

	if unavailable, ok := errors.AsType[*storeerr.Error](err); ok && unavailable != nil {
		return string(unavailable.Class())
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return pingReasonDeadline
	}

	// A pool with no connection to the database gives no class.
	if errors.Is(err, namespace.ErrUnavailable) {
		return pingReasonDown
	}

	return pingReasonOther
}

// pingErrorText returns the text of err for the log, on one line.
//
// Defense in depth: the stores return no credential in the error of a check.
// This function does not rely on them. It drops the address of a failed
// request, and hides a text that looks like a connection string.
func pingErrorText(err error) string {
	if requestErr, ok := errors.AsType[*url.Error](err); ok && requestErr != nil && requestErr.Err != nil {
		err = requestErr.Err
	}

	text := logLine(err.Error())
	lower := strings.ToLower(text)

	for _, mark := range []string{"://", "password", "passwd", "secret", "token", "user="} {
		if strings.Contains(lower, mark) {
			return hiddenPingError
		}
	}

	if len(text) > maxPingErrorBytes {
		return strings.ToValidUTF8(text[:maxPingErrorBytes], "") + " (cut)"
	}

	return text
}
