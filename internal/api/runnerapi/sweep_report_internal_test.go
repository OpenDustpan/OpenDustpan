package runnerapi

import (
	"errors"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
)

// TestSweepBoundReader proves the bound of the body of a sweep report at the
// handler: a body within the bound passes through, and the read past the
// bound returns an error that wraps runner.ErrReportTooLarge, so the handler
// answers 413.
func TestSweepBoundReader(t *testing.T) {
	t.Parallel()

	t.Run("body within the bound passes through", func(t *testing.T) {
		t.Parallel()

		b := &sweepBoundReader{source: strings.NewReader("hello"), limit: 5, seen: 0}

		got, err := io.ReadAll(b)
		if err != nil || string(got) != "hello" {
			t.Fatalf("read = %q, %v, want %q and no error", got, err, "hello")
		}
	})

	t.Run("read past the bound wraps ErrReportTooLarge", func(t *testing.T) {
		t.Parallel()

		b := &sweepBoundReader{source: strings.NewReader("hello!"), limit: 5, seen: 0}

		if _, err := io.ReadAll(b); !errors.Is(err, runner.ErrReportTooLarge) {
			t.Fatalf("read = %v, want an error that wraps ErrReportTooLarge", err)
		}
	})

	t.Run("empty body reads nothing", func(t *testing.T) {
		t.Parallel()

		b := &sweepBoundReader{source: strings.NewReader(""), limit: 5, seen: 0}

		got, err := io.ReadAll(b)
		if err != nil || len(got) != 0 {
			t.Fatalf("read = %q, %v, want no bytes and no error", got, err)
		}
	})
}
