package principal_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
)

// errReadFails is the failure of the reads of the fake readers.
var errReadFails = errors.New("read failed")

// fakeEndReader answers the reads of the break-glass accounts of the scope
// that the write of an adapter makes in its transaction.
type fakeEndReader struct {
	targetErr  error
	othersErr  error
	target     int64
	others     int64
	othersRead int
}

// CountEnabledBreakGlassTarget implements the end reader of the change.
func (f *fakeEndReader) CountEnabledBreakGlassTarget(context.Context, string) (int64, error) {
	return f.target, f.targetErr
}

// CountOtherEnabledBreakGlassInScope implements the end reader of the change.
func (f *fakeEndReader) CountOtherEnabledBreakGlassInScope(context.Context, string) (int64, error) {
	f.othersRead++

	return f.others, f.othersErr
}

// TestEnforceEnd sends each answer of the transaction reads to the rule of a
// disable and a delete. The set comes from the reads of the scope: the target
// and the other enabled accounts. A target that is the last enabled account
// is refused, a target with another enabled account passes, and a failed read
// fails closed.
func TestEnforceEnd(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		targetErr error
		othersErr error
		want      error
		name      string
		target    int64
		others    int64
	}{
		{
			name: "the target is the last enabled account", target: 1, others: 0,
			targetErr: nil, othersErr: nil, want: principal.ErrNoWorkingBreakGlass,
		},
		{
			name: "another enabled account remains", target: 1, others: 1,
			targetErr: nil, othersErr: nil, want: nil,
		},
		{
			name: "the target is no enabled account", target: 0, others: 0,
			targetErr: nil, othersErr: nil, want: nil,
		},
		{
			name: "the read of the target fails", target: 1, others: 0,
			targetErr: errReadFails, othersErr: nil, want: errReadFails,
		},
		{
			name: "the read of the others fails", target: 1, others: 0,
			targetErr: nil, othersErr: errReadFails, want: errReadFails,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := &fakeEndReader{
				targetErr: tc.targetErr, othersErr: tc.othersErr, target: tc.target, others: tc.others,
				othersRead: 0,
			}
			got := principal.Enforce(t.Context(), principal.NewBreakGlassChange(r, "prn-bg1", nil))

			if !errors.Is(got, tc.want) || (tc.want == nil && got != nil) {
				t.Fatalf("Enforce = %v, want %v", got, tc.want)
			}

			if (tc.targetErr != nil || tc.othersErr != nil) && errors.Is(got, principal.ErrNoWorkingBreakGlass) {
				t.Fatalf("a failed read answered %v, want the read error only", got)
			}

			if tc.targetErr == nil && r.othersRead != 1 {
				t.Fatalf("reads of the other accounts = %d, want 1: the set counts the scope", r.othersRead)
			}
		})
	}
}

// TestEnforceNilChange proves that a nil change and a change without a reader
// fail closed.
func TestEnforceNilChange(t *testing.T) {
	t.Parallel()

	if err := principal.Enforce(t.Context(), nil); !errors.Is(err, principal.ErrBreakGlassUnavailable) {
		t.Fatalf("Enforce(nil) = %v, want %v", err, principal.ErrBreakGlassUnavailable)
	}

	err := principal.Enforce(t.Context(), principal.NewBreakGlassChange(nil, "", nil))
	if !errors.Is(err, principal.ErrBreakGlassUnavailable) {
		t.Fatalf("Enforce(no reader) = %v, want %v", err, principal.ErrBreakGlassUnavailable)
	}
}
