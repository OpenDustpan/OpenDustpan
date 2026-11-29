package principal_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
)

var errCountRead = errors.New("count read failed")

// fixedCounter returns a ScopeCounter that answers n.
func fixedCounter(n int64) principal.ScopeCounter {
	return func(context.Context) (int64, error) { return n, nil }
}

// TestReadScopeCountFailsClosed proves that the floor check gets no count
// when the read of the scope cannot give one.
func TestReadScopeCountFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		counter principal.ScopeCounter
		want    error
	}{
		{name: "no counter", counter: nil, want: principal.ErrBreakGlassUnavailable},
		{
			name:    "the read fails",
			counter: func(context.Context) (int64, error) { return 3, errCountRead },
			want:    errCountRead,
		},
		{name: "a negative count", counter: fixedCounter(-1), want: principal.ErrBreakGlassUnavailable},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := principal.ReadScopeCount(t.Context(), tt.counter)
			if !errors.Is(err, tt.want) {
				t.Fatalf("ReadScopeCount = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestCheckBreakGlassFloor proves the floor of a restore on the counts that
// ReadScopeCount read.
func TestCheckBreakGlassFloor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		before, after int64
		want          error
	}{
		{name: "two live, one staged", before: 2, after: 1, want: principal.ErrNoWorkingBreakGlass},
		{name: "one live, none staged", before: 1, after: 0, want: principal.ErrNoWorkingBreakGlass},
		{name: "two live, two staged", before: 2, after: 2, want: nil},
		{name: "three live, two staged", before: 3, after: 2, want: nil},
		{name: "one live, one staged", before: 1, after: 1, want: nil},
		{name: "none live, one staged", before: 0, after: 1, want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			before, err := principal.ReadScopeCount(t.Context(), fixedCounter(tt.before))
			if err != nil {
				t.Fatalf("ReadScopeCount(before) = %v", err)
			}

			after, err := principal.ReadScopeCount(t.Context(), fixedCounter(tt.after))
			if err != nil {
				t.Fatalf("ReadScopeCount(after) = %v", err)
			}

			got := principal.CheckBreakGlassFloor(before, after)
			if !errors.Is(got, tt.want) {
				t.Fatalf("CheckBreakGlassFloor(%d, %d) = %v, want %v", tt.before, tt.after, got, tt.want)
			}
		})
	}
}
