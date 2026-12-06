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

var errWriteRead = errors.New("read failed")

// writeCase is one row of TestBreakGlassWriteEnforce.
type writeCase struct {
	name    string
	counts  []int64
	err     error
	nilRead bool
	want    error
}

// countRow builds a row whose reader returns the counts and never fails.
func countRow(name string, want error, counts ...int64) writeCase {
	return writeCase{name: name, counts: counts, err: nil, nilRead: false, want: want}
}

// runWriteCase calls Enforce before and after a write, as an adapter does,
// and checks the result of the second call.
func runWriteCase(t *testing.T, tc writeCase) {
	t.Helper()

	var reader *scriptedWriteReader

	change := principal.NewBreakGlassWrite(nil, "")
	if !tc.nilRead {
		reader = &scriptedWriteReader{counts: tc.counts, err: tc.err, scopes: nil}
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
}

// TestBreakGlassWriteEnforce is the table of the cases of a write that can
// lower the working count. Each row calls Enforce before and after the write,
// as an adapter does, and checks the result of the second call.
func TestBreakGlassWriteEnforce(t *testing.T) {
	t.Parallel()

	cases := []writeCase{
		countRow("lowers from three to two", nil, 3, 2),
		countRow("lowers from two to one", principal.ErrNoWorkingBreakGlass, 2, 1),
		countRow("lowers from two to zero", principal.ErrNoWorkingBreakGlass, 2, 0),
		countRow("lowers from one to zero", principal.ErrNoWorkingBreakGlass, 1, 0),
		countRow("keeps one", nil, 1, 1),
		countRow("keeps zero", nil, 0, 0),
		countRow("raises the count", nil, 1, 2),
		countRow("negative count", principal.ErrBreakGlassUnavailable, 2, -1),
		{name: "read fails", counts: []int64{2}, err: errWriteRead, nilRead: false, want: errWriteRead},
		{name: "nil reader", counts: nil, err: nil, nilRead: true, want: principal.ErrBreakGlassUnavailable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runWriteCase(t, tc)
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

			scope, ok := principal.WorkingGrantScope(tc.kind, tc.role, principal.HasCondition(tc.conditional), tc.ns)
			if ok != tc.want || scope != tc.wantScope {
				t.Fatalf("WorkingGrantScope = (%q, %v), want (%q, %v)", scope, ok, tc.wantScope, tc.want)
			}
		})
	}
}
