package principal_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

var errCountRead = errors.New("count read failed")

// fakeSwapReader answers the reads of a restore swap: the counts of each scope
// on each side, and the failures to return.
type fakeSwapReader struct {
	before    map[namespace.Name]int64
	after     map[namespace.Name]int64
	listErr   error
	countErr  error
	negatives bool
}

// newFakeSwapReader returns a reader of the counts before and after a swap
// that fails no read.
func newFakeSwapReader(before, after map[namespace.Name]int64) *fakeSwapReader {
	return &fakeSwapReader{before: before, after: after, listErr: nil, countErr: nil, negatives: false}
}

// BreakGlassScopes implements the swap reader of the change. The installation is no row.
func (f *fakeSwapReader) BreakGlassScopes(_ context.Context, side principal.Side) ([]namespace.Name, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}

	var out []namespace.Name

	for ns := range f.side(side) {
		if ns != "" {
			out = append(out, ns)
		}
	}

	return out, nil
}

// WorkingInScope implements the swap reader of the change.
func (f *fakeSwapReader) WorkingInScope(_ context.Context, side principal.Side, ns namespace.Name) (int64, error) {
	if f.countErr != nil {
		return 3, f.countErr
	}

	if f.negatives {
		return -1, nil
	}

	return f.side(side)[ns], nil
}

// side returns the counts of one side.
func (f *fakeSwapReader) side(side principal.Side) map[namespace.Name]int64 {
	if side == principal.SideBefore {
		return f.before
	}

	return f.after
}

// enforceSwap runs the two calls of a swap on r and returns the error of the
// first call that fails.
func enforceSwap(ctx context.Context, r *fakeSwapReader) error {
	c := principal.NewBreakGlassChange(nil, "", r)

	if err := principal.Enforce(ctx, c); err != nil {
		return err
	}

	return principal.Enforce(ctx, c)
}

// TestEnforceSwapFailsClosed proves that the floor check gets no count when
// the read of a scope cannot give one.
func TestEnforceSwapFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		fail func(r *fakeSwapReader)
		want error
	}{
		{name: "the list fails", fail: func(r *fakeSwapReader) { r.listErr = errCountRead }, want: errCountRead},
		{name: "the read fails", fail: func(r *fakeSwapReader) { r.countErr = errCountRead }, want: errCountRead},
		{
			name: "a negative count", fail: func(r *fakeSwapReader) { r.negatives = true },
			want: principal.ErrBreakGlassUnavailable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newFakeSwapReader(nil, nil)
			tt.fail(r)

			err := enforceSwap(t.Context(), r)
			if !errors.Is(err, tt.want) || errors.Is(err, principal.ErrNoWorkingBreakGlass) {
				t.Fatalf("Enforce = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestEnforceSwapFloor proves the floor of a restore on the counts that the
// reader returns, for the installation and for a namespace, and that a third
// call is an error.
func TestEnforceSwapFloor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		before, after int64
		ns            namespace.Name
		want          error
	}{
		{name: "two live, one staged", ns: "", before: 2, after: 1, want: principal.ErrNoWorkingBreakGlass},
		{name: "one live, none staged", ns: "", before: 1, after: 0, want: principal.ErrNoWorkingBreakGlass},
		{name: "two live, two staged", ns: "", before: 2, after: 2, want: nil},
		{name: "three live, two staged", ns: "", before: 3, after: 2, want: nil},
		{name: "one live, one staged", ns: "", before: 1, after: 1, want: nil},
		{name: "none live, one staged", ns: "", before: 0, after: 1, want: nil},
		{name: "a namespace: two live, one", ns: "acme", before: 2, after: 1, want: principal.ErrNoWorkingBreakGlass},
		{name: "a namespace: one live, none", ns: "acme", before: 1, after: 0, want: principal.ErrNoWorkingBreakGlass},
		{name: "a namespace: three live, two", ns: "acme", before: 3, after: 2, want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newFakeSwapReader(
				map[namespace.Name]int64{tt.ns: tt.before},
				map[namespace.Name]int64{tt.ns: tt.after},
			)

			got := enforceSwap(t.Context(), r)
			if !errors.Is(got, tt.want) {
				t.Fatalf("Enforce(%d, %d) = %v, want %v", tt.before, tt.after, got, tt.want)
			}
		})
	}

	c := principal.NewBreakGlassChange(nil, "", newFakeSwapReader(nil, nil))

	for range 2 {
		if err := principal.Enforce(t.Context(), c); err != nil {
			t.Fatalf("Enforce = %v, want nil", err)
		}
	}

	if err := principal.Enforce(t.Context(), c); !errors.Is(err, principal.ErrBreakGlassUnavailable) {
		t.Fatalf("third Enforce = %v, want %v", err, principal.ErrBreakGlassUnavailable)
	}
}
