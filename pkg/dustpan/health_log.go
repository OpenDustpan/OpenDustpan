package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"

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

// pingNotes keeps the last reason of each readiness check, so that the log
// has a line for each change and not for each probe. An empty reason is a
// check that passed. The zero value is ready for use.
type pingNotes struct {
	mu      sync.Mutex
	reasons map[pingKey]string
}

// change stores reason for key and reports whether it differs from the last
// one. The first result of a check that passes is no change.
func (n *pingNotes) change(key pingKey, reason string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.reasons[key] == reason {
		return false
	}

	if n.reasons == nil {
		n.reasons = make(map[pingKey]string)
	}

	n.reasons[key] = reason

	return true
}

// notePing logs the result of a readiness check when its reason differs from
// the last one. The answer of the probe is public and names the check only, so
// the log is the one place with the reason.
func (rd *readiness) notePing(ctx context.Context, key pingKey, err error) {
	reason := pingReason(err)
	if !rd.notes.change(key, reason) {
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
