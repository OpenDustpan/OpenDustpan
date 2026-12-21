package main

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// TestDropWithoutStepUser checks when the launcher drops its capabilities and
// what a failed drop gives.
//
// Removal test: ignore the error of the drop, and the row "capset ENOTSUP"
// gives launcher.ExitOK.
func TestDropWithoutStepUser(t *testing.T) {
	t.Parallel()

	stepUser := &launcher.StepUser{UID: 3000, GID: 3001}

	for _, tt := range []struct {
		name  string
		step  *launcher.StepUser
		err   error
		calls int
		want  launcher.ExitCode
	}{
		{"no step user", nil, nil, 1, launcher.ExitOK},
		{"capset ENOTSUP", nil, syscall.ENOTSUP, 1, launcher.ExitSandbox},
		{"capset EPERM", nil, syscall.EPERM, 1, launcher.ExitSandbox},
		{"a step user keeps its sets", stepUser, errors.New("not called"), 0, launcher.ExitOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var messages bytes.Buffer

			calls := 0
			got := dropWithoutStepUser(tt.step, slog.New(slog.NewTextHandler(&messages, nil)), func() error {
				calls++

				return tt.err
			})

			if got != tt.want || calls != tt.calls {
				t.Fatalf("exit %d after %d drops, want %d after %d", got, calls, tt.want, tt.calls)
			}

			if tt.want != launcher.ExitOK && !strings.Contains(messages.String(), tt.err.Error()) {
				t.Fatalf("messages = %q, want the reason %q", messages.String(), tt.err)
			}
		})
	}
}
