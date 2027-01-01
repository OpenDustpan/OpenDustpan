package classificationstore_test

import (
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/store/classificationstore"
)

// stagedRow is one row of StagedPrincipalQuery.
type stagedRow struct {
	namespaceID                                  *string
	subject, kind, ruleID, classifiedBy, ownerID string
	classifiedAtMs, tokens                       int64
}

// errScan reports a column that the fake of a scan does not know.
var errScan = errors.New("unknown column")

// scan gives the columns of r in the order of the query.
func (r stagedRow) scan(dest ...any) error {
	source, at, no := "oidc", int64(1), false
	values := []any{
		personID, &r.subject, &r.kind, &source, &at, &at, &no, r.namespaceID, "zoe", r.ruleID, r.classifiedAtMs,
		r.classifiedBy, r.ownerID, r.tokens,
	}

	if len(dest) != len(values) {
		return fmt.Errorf("%w: %d columns", errScan, len(dest))
	}

	for i, value := range values {
		if !set(dest[i], value) {
			return fmt.Errorf("%w: %d", errScan, i)
		}
	}

	return nil
}

// set stores value in dest, and reports whether the types fit.
func set(dest, value any) bool {
	return setAs[string](dest, value) || setAs[int64](dest, value) || setAs[*string](dest, value) ||
		setAs[*int64](dest, value) || setAs[*bool](dest, value)
}

func setAs[T any](dest, value any) bool {
	d, isDest := dest.(*T)

	v, isValue := value.(T)
	if isDest && isValue {
		*d = v
	}

	return isDest && isValue
}

// classifiedZoe makes the row a classified service principal with tokens.
func classifiedZoe(tokens int64) func(r *stagedRow) {
	return func(r *stagedRow) {
		r.subject, r.kind, r.ruleID, r.classifiedBy = "corp:zoe", "service", "scr-a", "ana"
		r.classifiedAtMs, r.tokens = 1, tokens
	}
}

// TestStagedDevPrincipal gives the check a dev principal with one value more
// than the username in each case. Only a username alone passes, and only when
// the data of the dev sign-in goes.
func TestStagedDevPrincipal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		want   error
		change func(r *stagedRow)
		name   string
		goes   bool
	}{
		{name: "a username alone", goes: true, change: func(*stagedRow) {}, want: nil},
		{
			name: "a username alone, and the data stays", goes: false, change: func(*stagedRow) {},
			want: classificationstore.ErrStagedRow,
		},
		{
			name: "a rule", goes: true, change: func(r *stagedRow) { r.ruleID = "scr-a" },
			want: classificationstore.ErrStagedRow,
		},
		{
			name: "a time", goes: true, change: func(r *stagedRow) { r.classifiedAtMs = 1 },
			want: classificationstore.ErrStagedRow,
		},
		{
			name: "an actor", goes: true, change: func(r *stagedRow) { r.classifiedBy = "ana" },
			want: classificationstore.ErrStagedRow,
		},
		{
			name: "an owner", goes: true, change: func(r *stagedRow) { r.ownerID = "prn-b" },
			want: classificationstore.ErrStagedRow,
		},
		{
			name: "a namespace", goes: true, change: func(r *stagedRow) { r.namespaceID = new("ns-acme") },
			want: classificationstore.ErrStagedRow,
		},
		{
			name: "a subject of a provider, as a person", goes: false,
			change: func(r *stagedRow) { r.subject = "corp:zoe" }, want: nil,
		},
		{
			name: "a person with tokens", goes: false,
			change: func(r *stagedRow) { r.subject, r.tokens = "corp:zoe", 2 }, want: nil,
		},
		{name: "a service principal", goes: false, change: classifiedZoe(0), want: nil},
		{
			name: "a service principal with a token", goes: false, change: classifiedZoe(1),
			want: classificationstore.ErrStagedRow,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			row := stagedRow{
				namespaceID: nil, subject: "dev:zoe", kind: "person", ruleID: "", classifiedBy: "", ownerID: "",
				classifiedAtMs: 0, tokens: 0,
			}
			tc.change(&row)

			err := classificationstore.PrincipalCheck{DevDataGoes: tc.goes}.Row(row.scan)
			if !errors.Is(err, tc.want) {
				t.Errorf("check = %v, want %v", err, tc.want)
			}
		})
	}
}
