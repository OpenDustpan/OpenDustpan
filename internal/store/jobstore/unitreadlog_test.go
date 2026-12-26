package jobstore_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
)

var errUnitReadCause = errors.New("disk I/O error")

// TestLogUnitRead proves that a failed read logs its cause at error level, and
// that a canceled request logs it at info level.
func TestLogUnitRead(t *testing.T) {
	t.Parallel()

	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	for level, ctx := range map[string]context.Context{"ERROR": t.Context(), "INFO": canceled} {
		var logs bytes.Buffer

		jobstore.LogUnitRead(ctx, slog.New(slog.NewTextHandler(&logs, nil)), "unit-1", errUnitReadCause)

		for _, want := range []string{"level=" + level, "unit_id=unit-1", errUnitReadCause.Error()} {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("log = %s, want %s", logs.String(), want)
			}
		}
	}
}
