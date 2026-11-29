package principal_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
)

// errReadFails is the failure of the reads of fakeEnabledReader.
var errReadFails = errors.New("read failed")

// fakeEnabledReader answers the reads of the break-glass accounts of the
// installation that the write of an adapter makes in its transaction.
type fakeEnabledReader struct {
	targetErr  error
	othersErr  error
	target     int64
	others     int64
	targetRead int
	othersRead int
}

// CountEnabledBreakGlassPrincipal implements principal.EnabledBreakGlassReader.
func (f *fakeEnabledReader) CountEnabledBreakGlassPrincipal(context.Context, string) (int64, error) {
	f.targetRead++

	return f.target, f.targetErr
}

// CountOtherEnabledBreakGlassPrincipals implements
// principal.EnabledBreakGlassReader.
func (f *fakeEnabledReader) CountOtherEnabledBreakGlassPrincipals(context.Context, string) (int64, error) {
	f.othersRead++

	return f.others, f.othersErr
}

// TestRequireNotLast sends each answer of the transaction reads to the rule
// of a disable and a delete. The set comes from the reads of the scope: the
// target and the other enabled accounts. A target that is the last enabled
// account is refused, a target with another enabled account passes, also when
// the call comes before the write, and a failed read fails closed.
func TestRequireNotLast(t *testing.T) {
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

			r := &fakeEnabledReader{
				targetErr: tc.targetErr, othersErr: tc.othersErr, target: tc.target, others: tc.others,
				targetRead: 0, othersRead: 0,
			}
			got := principal.RequireNotLast(t.Context(), r, "prn-bg1")

			if !errors.Is(got, tc.want) || (tc.want == nil && got != nil) {
				t.Fatalf("RequireNotLast = %v, want %v", got, tc.want)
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
