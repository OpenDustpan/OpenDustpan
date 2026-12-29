package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
)

// failingWarnings is a gate port whose check for needed facts returns err.
type failingWarnings struct {
	GateConfig

	err error
}

func (f failingWarnings) GateWarnings(context.Context, gate.Gate) ([]string, error) {
	return nil, f.err
}

// TestGateWarningsLogsOnlyAFault proves that a gate that the save refuses anyway writes
// no warning to the log, and that another error does.
func TestGateWarningsLogsOnlyAFault(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err  error
		logs bool
	}{
		"not valid":   {fmt.Errorf("%w: x", gate.ErrInvalid), false},
		"above limit": {fmt.Errorf("%w: x", gate.ErrLimit), false},
		"no engine":   {fmt.Errorf("%w: x", gate.ErrUnavailable), true},
		"other":       {errors.ErrUnsupported, true},
	} {
		var (
			h   Handler
			out bytes.Buffer
			g   gate.Gate
		)

		h.logger, h.gates = slog.New(slog.NewTextHandler(&out, nil)), failingWarnings{GateConfig: nil, err: tc.err}

		if got := h.gateWarnings(t.Context(), g); len(got) != 1 || !strings.Contains(got[0], "could not find out") {
			t.Errorf("%s: gateWarnings() = %q, want one warning", name, got)
		}

		if logged := out.Len() > 0; logged != tc.logs {
			t.Errorf("%s: log = %q, want a line = %v", name, out.String(), tc.logs)
		}
	}
}
