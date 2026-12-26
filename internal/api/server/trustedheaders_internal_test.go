package server

import (
	"context"
	"log/slog"
	"testing"
	"time"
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

// WatchDamageReports calls seen for each ERROR line of h, with whether another
// request can read the providers at that time.
func (h *Handler) WatchDamageReports(seen func(free bool)) {
	h.logger = slog.New(damageLog{Handler: slog.DiscardHandler, seen: func() { seen(len(h.headers.reading) == 0) }})
}

// damageLog calls seen for each ERROR line.
type damageLog struct {
	slog.Handler

	seen func()
}

// Enabled reports whether level is ERROR.
func (damageLog) Enabled(_ context.Context, level slog.Level) bool { return level >= slog.LevelError }

// Handle calls seen.
func (l damageLog) Handle(context.Context, slog.Record) error {
	l.seen()

	return nil
}
