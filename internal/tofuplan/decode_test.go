package tofuplan_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/reviewrequest"
)

const planWithClosure = `{
  "format_version": "1.0",
  "resource_changes": [
    {"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["delete", "create"]}},
    {"address": "aws_instance.app", "mode": "managed", "change": {"actions": ["update"]}}
  ],
  "configuration": {
    "root_module": {
      "resources": [
        {"address": "aws_instance.app", "mode": "managed",
         "expressions": {"ami": {"references": ["aws_instance.web.private_ip"]}}}
      ]
    }
  },
  "prior_state": {
    "values": {
      "root_module": {
        "resources": [
          {"address": "aws_instance.web"},
          {"address": "aws_instance.app", "dependencies": ["aws_instance.web"]}
        ]
      }
    }
  },
  "relevant_attributes": [{"resource": "aws_instance.web", "attribute": ["private_ip"]}]
}`

const planOfOtherResource = `{
  "format_version": "1.0",
  "resource_changes": [
    {"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}
  ]
}`

// TestDecodePlan proves that the decoder builds a provable plan graph.
func TestDecodePlan(t *testing.T) {
	t.Parallel()

	a := decodePlan(t, planWithClosure)
	b := decodePlan(t, planOfOtherResource)

	if !a.Provable() {
		t.Fatal("the plan with a closure is not provable")
	}

	if res := reviewrequest.ProveReplaceDisjoint(a, b); !res.Disjoint {
		t.Fatalf("ProveReplaceDisjoint(a, b) = %+v, want disjoint", res)
	}
}

// TestDecodeHostilePlans proves that each hostile plan gives an error or a
// graph that the checker cannot prove.
func TestDecodeHostilePlans(t *testing.T) {
	t.Parallel()

	t.Run("a plan above 64 MiB", func(t *testing.T) {
		t.Parallel()

		_, err := tofuplan.Decode(repeatingReader{}, tofuplan.MaxPlanBytes)
		if !errors.Is(err, tofuplan.ErrPlanTooLarge) {
			t.Fatalf("Decode() error = %v, want ErrPlanTooLarge", err)
		}
	})

	tests := []struct {
		name string
		plan string
		// want is the outcome that the decoder must give.
		want outcome
	}{
		{
			name: "an unknown format version",
			plan: `{"format_version": "99.0", "resource_changes": []}`,
			want: outcomeError,
		},
		{
			name: "an address with a newline",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web\nwebserver", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "an address with a path escape",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "../aws_instance.web", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "a reference cycle",
			plan: `{"format_version": "1.0",
				"resource_changes": [
					{"address": "aws_instance.a", "change": {"actions": ["update"]}},
					{"address": "aws_instance.b", "change": {"actions": ["update"]}}],
				"prior_state": {"values": {"root_module": {"resources": [
					{"address": "aws_instance.a", "dependencies": ["aws_instance.b"]},
					{"address": "aws_instance.b", "dependencies": ["aws_instance.a"]}]}}}}`,
			want: outcomeError,
		},
		{
			name: "duplicate operations",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "change": {"actions": ["update"]}},
				{"address": "aws_instance.web", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "an edge to an unknown address",
			plan: `{"format_version": "1.0",
				"resource_changes": [{"address": "aws_instance.web", "change": {"actions": ["update"]}}],
				"prior_state": {"values": {"root_module": {"resources": [
					{"address": "aws_instance.web", "dependencies": ["aws_instance.missing"]}]}}}}`,
			want: outcomeUnprovable,
		},
		{
			name: "a module output with no resolution",
			plan: `{"format_version": "1.0",
				"resource_changes": [
					{"address": "aws_instance.web", "change": {"actions": ["delete", "create"]}},
					{"address": "aws_instance.app", "change": {"actions": ["update"]}}],
				"configuration": {"root_module": {"resources": [
					{"address": "aws_instance.app",
					 "expressions": {"web": {"references": ["module.app.output"]}}}]}}}`,
			want: outcomeUnprovable,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkHostilePlan(t, tc.plan, tc.want)
		})
	}
}

// outcome is the result that a hostile plan must give.
type outcome int

const (
	// outcomeError is a plan that the decoder must refuse.
	outcomeError outcome = iota
	// outcomeUnprovable is a plan that the decoder accepts as a graph that
	// the checker cannot prove.
	outcomeUnprovable
)

// checkHostilePlan proves the outcome of one hostile plan.
func checkHostilePlan(t *testing.T, plan string, want outcome) {
	t.Helper()

	graph, err := tofuplan.Decode(strings.NewReader(plan), tofuplan.MaxPlanBytes)

	switch want {
	case outcomeError:
		if err == nil {
			t.Fatalf("Decode() = %+v, want an error", graph)
		}
	case outcomeUnprovable:
		if err == nil && graph.Provable() {
			t.Fatal("Decode() = a provable graph, want a graph that is not provable")
		}
	default:
		t.Fatalf("unknown outcome %d", want)
	}
}

// repeatingReader is an endless stream of spaces.
type repeatingReader struct{}

// Read fills p with spaces.
func (repeatingReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}

	return len(p), nil
}

// decodePlan decodes one plan, or fails the test.
func decodePlan(t *testing.T, plan string) reviewrequest.PlanGraph {
	t.Helper()

	graph, err := tofuplan.Decode(strings.NewReader(plan), tofuplan.MaxPlanBytes)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}

	return graph
}
