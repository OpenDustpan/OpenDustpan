package principal_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// scriptedWriteReader returns the counts in order, one for each read, and the
// error err for each read after the counts end.
type scriptedWriteReader struct {
	counts []int64
	err    error
	scopes []namespace.Name
}

func (r *scriptedWriteReader) CountWorkingInScope(_ context.Context, ns namespace.Name) (int64, error) {
	r.scopes = append(r.scopes, ns)

	if len(r.counts) == 0 {
		return 0, r.err
	}

	n := r.counts[0]
	r.counts = r.counts[1:]

	return n, nil
}

// TestBreakGlassWriteEnforce is the table of the cases of a write that can
// lower the working count. Each row calls Enforce before and after the write,
// as an adapter does, and checks the result of the second call.
func TestBreakGlassWriteEnforce(t *testing.T) {
	t.Parallel()

	readErr := errors.New("read failed")

	cases := []struct {
		name    string
		counts  []int64
		err     error
		nilRead bool
		want    error
	}{
		{name: "lowers from three to two", counts: []int64{3, 2}, want: nil},
		{name: "lowers from two to one", counts: []int64{2, 1}, want: principal.ErrNoWorkingBreakGlass},
		{name: "lowers from two to zero", counts: []int64{2, 0}, want: principal.ErrNoWorkingBreakGlass},
		{name: "lowers from one to zero", counts: []int64{1, 0}, want: principal.ErrNoWorkingBreakGlass},
		{name: "keeps one", counts: []int64{1, 1}, want: nil},
		{name: "keeps zero", counts: []int64{0, 0}, want: nil},
		{name: "raises the count", counts: []int64{1, 2}, want: nil},
		{name: "negative count", counts: []int64{2, -1}, want: principal.ErrBreakGlassUnavailable},
		{name: "read fails", counts: []int64{2}, err: readErr, want: readErr},
		{name: "nil reader", nilRead: true, want: principal.ErrBreakGlassUnavailable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var change *principal.BreakGlassChange

			reader := &scriptedWriteReader{counts: tc.counts, err: tc.err, scopes: nil}
			if tc.nilRead {
				change = principal.NewBreakGlassWrite(nil, "")
			} else {
				change = principal.NewBreakGlassWrite(reader, "")
			}

			if err := principal.Enforce(t.Context(), change); err != nil && !tc.nilRead {
				t.Fatalf("first Enforce = %v, want nil", err)
			}

			got := principal.Enforce(t.Context(), change)

			if tc.want == nil {
				if got != nil {
					t.Fatalf("second Enforce = %v, want nil", got)
				}

				return
			}

			if !errors.Is(got, tc.want) {
				t.Fatalf("second Enforce = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestBreakGlassWriteThirdCallFails proves that a third call fails closed:
// the change covers one write.
func TestBreakGlassWriteThirdCallFails(t *testing.T) {
	t.Parallel()

	change := principal.NewBreakGlassWrite(&scriptedWriteReader{counts: []int64{3, 3, 3}, err: nil, scopes: nil}, "")

	for range 2 {
		if err := principal.Enforce(t.Context(), change); err != nil {
			t.Fatalf("Enforce = %v, want nil", err)
		}
	}

	if err := principal.Enforce(t.Context(), change); !errors.Is(err, principal.ErrBreakGlassUnavailable) {
		t.Fatalf("third Enforce = %v, want ErrBreakGlassUnavailable", err)
	}
}

// TestBreakGlassWriteReadsItsScope proves that both reads name the scope of
// the change.
func TestBreakGlassWriteReadsItsScope(t *testing.T) {
	t.Parallel()

	reader := &scriptedWriteReader{counts: []int64{3, 3}, err: nil, scopes: nil}
	change := principal.NewBreakGlassWrite(reader, "team-a")

	for range 2 {
		if err := principal.Enforce(t.Context(), change); err != nil {
			t.Fatalf("Enforce = %v, want nil", err)
		}
	}

	if len(reader.scopes) != 2 || reader.scopes[0] != "team-a" || reader.scopes[1] != "team-a" {
		t.Fatalf("scopes read = %v, want [team-a team-a]", reader.scopes)
	}
}

// TestWorkingGrantScope is the table of the grants that can make a break-glass
// account work.
func TestWorkingGrantScope(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		kind, role  string
		conditional bool
		ns          namespace.Name
		wantScope   namespace.Name
		want        bool
	}{
		{"site administrator", "installation", "site-administrator", false, "", "", true},
		{"account administrator", "installation", "account-administrator", false, "", "", true},
		{"namespace admin", "namespace", "admin", false, "team-a", "team-a", true},
		{"conditional", "installation", "site-administrator", true, "", "", false},
		{"viewer", "installation", "viewer", false, "", "", false},
		{"admin on the installation", "installation", "admin", false, "", "", false},
		{"site administrator on a namespace", "namespace", "site-administrator", false, "team-a", "", false},
		{"namespace admin with no namespace", "namespace", "admin", false, "", "", false},
		{"unknown kind", "stack", "admin", false, "team-a", "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			scope, ok := principal.WorkingGrantScope(tc.kind, tc.role, tc.conditional, tc.ns)
			if ok != tc.want || scope != tc.wantScope {
				t.Fatalf("WorkingGrantScope = (%q, %v), want (%q, %v)", scope, ok, tc.wantScope, tc.want)
			}
		})
	}
}
