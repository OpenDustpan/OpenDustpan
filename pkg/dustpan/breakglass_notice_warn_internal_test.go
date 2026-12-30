package dustpan

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestWarnNoBreakGlassNotice checks the one Warn line at startup when the
// principal store cannot write the disable notice, and no line when it can.
func TestWarnNoBreakGlassNotice(t *testing.T) {
	t.Parallel()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	for _, tc := range []struct {
		name  string
		store principal.Store
		want  int
	}{
		{"store with the port", st, 0},
		// The embedding hides the method of the port.
		{"store without the port", struct{ principal.Store }{Store: st}, 1},
	} {
		svc, svcErr := principal.NewService(principal.Config{
			Store: tc.store, Guard: principal.AdminOnlyGuard{}, GroupReach: nil, TempAdmins: nil,
			Namespaces: nil, Tokens: nil, Now: nil, NewID: nil,
		})
		if svcErr != nil {
			t.Fatalf("%s: new service: %v", tc.name, svcErr)
		}

		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logs, nil))
		warnNoBreakGlassNotice(logger, svc)

		got := strings.Count(logs.String(), "level=WARN msg=\"break-glass notice:")
		if got != tc.want || strings.Count(logs.String(), "\n") != tc.want {
			t.Errorf("%s: %d Warn lines, want %d: %q", tc.name, got, tc.want, logs.String())
		}
	}
}
