package main

import (
	"errors"
	"fmt"
	"testing"
)

// errPlain is an error that carries no exit code.
var errPlain = errors.New("plain")

// TestExitCodeOf proves that the exit code of `main` comes from the error:
// a step-invalid refusal gives 2, a joined set of refuseals gives 2, and any
// other error gives 1.
func TestExitCodeOf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want int
	}{
		{"no error", nil, 0},
		{"a step-invalid refusal", &stepInvalidError{text: "a bad step"}, stepInvalidExit},
		{
			"a joined refusal",
			errors.Join(&stepInvalidError{text: "one"}, &stepInvalidError{text: "two"}),
			stepInvalidExit,
		},
		{"a plain error", errPlain, 1},
		{"a wrapped refusal", fmt.Errorf("run the command: %w", &stepInvalidError{text: "x"}), stepInvalidExit},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := exitCodeOf(tt.err); got != tt.want {
				t.Fatalf("exitCodeOf(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
}
