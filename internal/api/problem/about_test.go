package problem_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/errcode"
)

// TestAboutIsInTheArgsOfACodeThatDeclaresNone proves that the writer adds the
// unit of an answer to errorArgs, leaves out an empty state, and never changes
// the arguments of a code that declares its own.
func TestAboutIsInTheArgsOfACodeThatDeclaresNone(t *testing.T) {
	t.Parallel()

	unit := problem.Unit{ID: "unt-1", Tool: "OpenTofu", Name: "network"}
	damaged := problem.New(http.StatusConflict, errcode.JobDamaged, "damaged")
	short := problem.New(http.StatusBadRequest, errcode.PasswordTooShort, "short", errcode.Quantity("minLength", 12))

	tests := []struct {
		name  string
		p     problem.Problem
		about *problem.AboutUnit
		want  string
	}{
		{"no unit", damaged, nil, "null"},
		{
			"unit and state", damaged, &problem.AboutUnit{Unit: unit, State: "running", Deleted: false},
			`{"state":"running","unit":{"id":"unt-1","tool":"OpenTofu","name":"network"}}`,
		},
		{
			"unit with no state", damaged, &problem.AboutUnit{Unit: unit, State: "", Deleted: false},
			`{"unit":{"id":"unt-1","tool":"OpenTofu","name":"network"}}`,
		},
		{
			"a deleted unit has no name", damaged, &problem.AboutUnit{Unit: unit, State: "", Deleted: true},
			`{"unit":{"id":"unt-1","tool":"","name":"","deleted":true}}`,
		},
		{
			"a code that declares arguments",
			short,
			&problem.AboutUnit{Unit: unit, State: "running", Deleted: false},
			`{"minLength":12}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := tc.p
			p.About = tc.about

			rec := httptest.NewRecorder()
			problem.Writer{
				Logger: slog.New(slog.DiscardHandler), KeepDenied: nil, Classify: nil,
			}.WriteProblem(t.Context(), rec, p)

			var got struct {
				ErrorArgs json.RawMessage `json:"errorArgs"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode %q: %v", rec.Body.String(), err)
			}

			args := string(got.ErrorArgs)
			if args == "" {
				args = "null"
			}

			if args != tc.want {
				t.Errorf("errorArgs = %s, want %s", args, tc.want)
			}
		})
	}
}
