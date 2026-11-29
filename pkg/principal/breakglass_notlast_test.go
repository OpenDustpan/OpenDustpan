package principal_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
)

// errReadFails is the failure of the read of fakeEnabledReader.
var errReadFails = errors.New("read failed")

// fakeEnabledReader answers the read of the enabled break-glass account that
// the write of an adapter makes in its transaction.
type fakeEnabledReader struct {
	err   error
	count int64
	reads int
}

// CountEnabledBreakGlassPrincipal implements principal.EnabledBreakGlassReader.
func (f *fakeEnabledReader) CountEnabledBreakGlassPrincipal(context.Context, string) (int64, error) {
	f.reads++

	return f.count, f.err
}

// TestRequireNotLast sends each answer of the transaction read to the rule
// of a disable and a delete. The set comes from the read, so a row that reads
// an enabled account is refused, a row that reads none passes, and a failed
// read fails closed.
//
// The fake reads only the row of id, as the adapters do after a conditional
// write that matched no row. RequireNotLast does not count the other accounts,
// so a case with two enabled accounts is not a case of this function: the
// conformance case testNoWorkingBreakGlassRefused in principaltest disables
// one of two enabled accounts through each adapter and checks that only the
// write on the last one is refused.
func TestRequireNotLast(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err   error
		want  error
		name  string
		count int64
	}{
		{name: "the target is an enabled account", count: 1, err: nil, want: principal.ErrNoWorkingBreakGlass},
		{name: "the target is no enabled account", count: 0, err: nil, want: nil},
		{name: "the read fails", count: 0, err: errReadFails, want: errReadFails},
		{name: "the read fails with a count", count: 1, err: errReadFails, want: errReadFails},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := &fakeEnabledReader{err: tc.err, count: tc.count, reads: 0}
			got := principal.RequireNotLast(t.Context(), r, "prn-bg1")

			if !errors.Is(got, tc.want) || (tc.want == nil && got != nil) {
				t.Fatalf("RequireNotLast = %v, want %v", got, tc.want)
			}

			if r.reads != 1 {
				t.Fatalf("reads = %d, want 1: the set comes from one read", r.reads)
			}

			if tc.err != nil && errors.Is(got, principal.ErrNoWorkingBreakGlass) {
				t.Fatalf("a failed read answered %v, want the read error only", got)
			}
		})
	}
}
