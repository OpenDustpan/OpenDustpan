package server

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
)

// TestDamageIsReportedOnce proves that a damaged provider is reported when it
// appears or changes, and not at each read of the providers.
func TestDamageIsReportedOnce(t *testing.T) {
	t.Parallel()

	of := func(broken string) *headerRules { return &headerRules{readAt: time.Time{}, broken: broken, rules: nil} }

	for name, tc := range map[string]struct {
		last *headerRules
		next string
		want bool
	}{
		"first read, damaged":  {nil, "iap: x", true},
		"first read, sound":    {nil, "", false},
		"the same damage":      {of("iap: x"), "iap: x", false},
		"another damage":       {of("iap: x"), "iap: y", true},
		"damage after a sound": {of(""), "iap: x", true},
		"repaired":             {of("iap: x"), "", false},
	} {
		if got := of(tc.next).newDamage(tc.last); got != tc.want {
			t.Errorf("%s: newDamage = %t, want %t", name, got, tc.want)
		}
	}
}

// TestDamagedReasonKeepsTheCommand proves that the audit reason names the damaged
// provider first and keeps the command also when the damage text is too long.
func TestDamagedReasonKeepsTheCommand(t *testing.T) {
	t.Parallel()

	for _, text := range []string{"iap: x", "iap: " + strings.Repeat("ü", audit.MaxReasonLen)} {
		got := damagedReason(text, audit.MaxReasonLen)
		if len(got) > audit.MaxReasonLen || !strings.Contains(got, ": iap: ") || !strings.HasSuffix(got, wayInText) {
			t.Errorf(
				"reason = %q (%d bytes), want iap, then the command, in %d bytes",
				got,
				len(got),
				audit.MaxReasonLen,
			)
		}
	}

	if !strings.Contains(wayInText, "opendustpan host create-temp-admin") {
		t.Errorf("way in = %q, want the command", wayInText)
	}
}

// WatchDamageReports calls seen for each ERROR line of h that names the way in, with whether another
// request can read the providers at that time.
func (h *Handler) WatchDamageReports(seen func(free bool)) {
	h.logger = slog.New(damageLog{Handler: slog.DiscardHandler, seen: func() { seen(len(h.headers.reading) == 0) }})
}

// damageLog calls seen for each ERROR line that names the way in.
type damageLog struct {
	slog.Handler

	seen func()
}

// Enabled reports whether level is ERROR.
func (damageLog) Enabled(_ context.Context, level slog.Level) bool { return level >= slog.LevelError }

// Handle calls seen when the line names the way in.
func (l damageLog) Handle(_ context.Context, r slog.Record) error {
	if strings.Contains(r.Message, "run opendustpan host create-temp-admin on the server host") {
		l.seen()
	}

	return nil
}
