package storeerr_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errDriver stands for the error of the driver, with text that must not
// reach the error of the store.
var errDriver = errors.New("driver text with secret detail")

// TestErrorWrapsTheSentinelsOfItsClass proves that each class wraps
// namespace.ErrUnavailable, so the API answers 503, and that only the classes
// of a database that cannot be reached wrap namespace.ErrUnreachable, so
// background work waits for those and counts the others as failures. The text
// of each error holds the class and no driver text.
func TestErrorWrapsTheSentinelsOfItsClass(t *testing.T) {
	t.Parallel()

	tests := []struct {
		class       storeerr.Class
		unreachable bool
	}{
		{storeerr.ConnectionFailed, true},
		{storeerr.Shutdown, true},
		{storeerr.ReadOnly, true},
		{storeerr.Capacity, false},
		{storeerr.Busy, false},
		{storeerr.StatementTimeout, false},
		{storeerr.TransactionTimeout, false},
		{storeerr.Class("not a class"), false},
	}

	for _, tc := range tests {
		t.Run(string(tc.class), func(t *testing.T) {
			t.Parallel()

			err := storeerr.New(tc.class, errDriver)
			checkText(t, err, tc.class)

			if got := errors.Is(err, namespace.ErrUnreachable); got != tc.unreachable {
				t.Errorf("%q wraps ErrUnreachable = %t, want %t", tc.class, got, tc.unreachable)
			}
		})
	}
}

// checkText checks that err of class wraps ErrUnavailable and the driver
// error, and that its text holds the class and no driver text.
func checkText(t *testing.T, err *storeerr.Error, class storeerr.Class) {
	t.Helper()

	if !errors.Is(err, namespace.ErrUnavailable) {
		t.Errorf("%q does not wrap ErrUnavailable", class)
	}

	if !errors.Is(err, errDriver) {
		t.Errorf("%q lost the driver error", class)
	}

	if strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), string(class)) {
		t.Errorf("text %q, want the class and no driver text", err)
	}

	if !storeerr.Is(err) {
		t.Errorf("Is(%v) = false", err)
	}
}

// driverError stands for the error type of a driver.
type driverError struct{ msg string }

// Error returns the text of the driver error.
func (e *driverError) Error() string { return e.msg }

// TestStepKeepsTheDriverOutOfTheChain proves that Step puts the text of a
// driver error in its text and not in its chain, and keeps only the
// sentinels that a caller may act on.
func TestStepKeepsTheDriverOutOfTheChain(t *testing.T) {
	t.Parallel()

	driver := &driverError{msg: "driver text"}

	tests := []struct {
		name      string
		err       error
		wantIs    error
		wantNotIs error
		wantText  string
	}{
		{
			name: "driver error", err: fmt.Errorf("query: %w", driver),
			wantIs: nil, wantNotIs: namespace.ErrUnavailable, wantText: "driver text",
		},
		{
			name: "canceled context", err: fmt.Errorf("query: %w: %w", context.Canceled, driver),
			wantIs: context.Canceled, wantNotIs: namespace.ErrUnavailable, wantText: "driver text",
		},
		{
			name: "expired context", err: fmt.Errorf("query: %w", context.DeadlineExceeded),
			wantIs: context.DeadlineExceeded, wantNotIs: context.Canceled, wantText: "deadline",
		},
		{
			name: "database that does not answer", err: storeerr.New(storeerr.Busy, driver),
			wantIs: namespace.ErrUnavailable, wantNotIs: context.Canceled, wantText: "database is busy",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := storeerr.Step("insert thing", tc.err)

			if got == nil || !strings.HasPrefix(got.Error(), "insert thing: ") ||
				!strings.Contains(got.Error(), tc.wantText) {
				t.Fatalf("Step() = %v, want the step first and %q in the text", got, tc.wantText)
			}

			if tc.wantIs != nil && !errors.Is(got, tc.wantIs) {
				t.Fatalf("errors.Is(%v, %v) = false, want true", got, tc.wantIs)
			}

			if errors.Is(got, tc.wantNotIs) {
				t.Fatalf("errors.Is(%v, %v) = true, want false", got, tc.wantNotIs)
			}
		})
	}
}

// TestStepRefusesTheDriverTypeInTheChain proves that errors.As finds no
// driver type in the result for a driver error, and that Step(nil) is nil.
func TestStepRefusesTheDriverTypeInTheChain(t *testing.T) {
	t.Parallel()

	if got := storeerr.Step("insert thing", nil); got != nil {
		t.Fatalf("Step(nil) = %v, want nil", got)
	}

	got := storeerr.Step("insert thing", fmt.Errorf("query: %w", &driverError{msg: "driver text"}))
	if _, ok := errors.AsType[*driverError](got); ok {
		t.Fatalf("Step() = %v, the driver type is in the chain", got)
	}
}
