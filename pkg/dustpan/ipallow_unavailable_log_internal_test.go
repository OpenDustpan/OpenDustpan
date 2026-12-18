package dustpan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// downServer is an audit.ServerStore whose append fails with err.
type downServer struct{ err error }

// AppendServer implements audit.ServerStore.
func (d downServer) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, d.err
}

var errDriverText = errors.New("SECRET-driver-text")

// TestAllowlistAppendFailureNamesTheOutage proves that the log line of a failed
// append of a denial says whether the database does not answer, and holds no
// text of the error. The line is the only record when the database is down.
// It fails when the field is removed.
func TestAllowlistAppendFailureNamesTheOutage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			"database down", fmt.Errorf("append: %w: %w", namespace.ErrUnavailable, errDriverText),
			"database_unavailable=true",
		},
		{"other failure", fmt.Errorf("append: %w", errDriverText), "database_unavailable=false"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			a := allowlistAudit{
				store: downServer{err: tc.err}, limiter: nil, now: nil,
				logger: slog.New(slog.NewTextHandler(&out, nil)),
			}

			var entry audit.Entry

			if a.append(t.Context(), entry, allowScopeInstallation) {
				t.Fatal("append reported a stored entry")
			}

			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("log %q does not hold %q", out.String(), tc.want)
			}

			if strings.Contains(out.String(), "SECRET") {
				t.Errorf("log %q holds the text of the error", out.String())
			}
		})
	}
}
