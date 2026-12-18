package durable_test

import (
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errDriverText = errors.New("SECRET-driver-text")

// TestErrorClassNamesADatabaseOutage proves that a claim that fails because the
// database does not answer logs its own class, not the catch-all "error". The
// class holds no text of the error. It fails when a class is removed.
func TestErrorClassNamesADatabaseOutage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"unavailable", fmt.Errorf("claim: %w", namespace.ErrUnavailable), "database_unavailable"},
		{
			"unreachable", fmt.Errorf("claim: %w: %w", namespace.ErrUnreachable, namespace.ErrUnavailable),
			"database_unreachable",
		},
		{"other", fmt.Errorf("claim: %w", errDriverText), "error"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := durable.ErrorClass(tc.err); got != tc.want {
				t.Errorf("ErrorClass = %q, want %q", got, tc.want)
			}
		})
	}
}
