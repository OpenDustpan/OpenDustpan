package tofuplan_test

import (
	"errors"
	"slices"
	"strconv"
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

// TestDecodeReferenceKeepsTheModulePrefix proves that a reference from a
// module resolves to the resource of that module, not to a same-named
// resource of the root module.
func TestDecodeReferenceKeepsTheModulePrefix(t *testing.T) {
	t.Parallel()

	plan := `{
	  "format_version": "1.0",
	  "resource_changes": [
	    {"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}},
	    {"address": "module.app.aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}}
	  ],
	  "configuration": {
	    "root_module": {
	      "resources": [
	        {"address": "aws_instance.web", "mode": "managed",
	         "expressions": {"ami": {"references": ["var.ami"]}}}
	      ],
	      "module_calls": {
	        "app": {
	          "module": {
	            "resources": [
	              {"address": "aws_instance.web", "mode": "managed",
	               "expressions": {"ami": {"references": ["aws_instance.web.private_ip"]}}}
	            ]
	          }
	        }
	      }
	    }
	  }
	}`

	graph := decodePlan(t, plan)

	reads := graph.Reads()
	if slices.Contains(reads, "aws_instance.web") {
		t.Fatalf("Reads() = %v, want no read of the root aws_instance.web", reads)
	}

	if !slices.Contains(reads, "module.app.aws_instance.web") {
		t.Fatalf("Reads() = %v, want a read of module.app.aws_instance.web", reads)
	}
}

// TestDecodeCountedResourceExpandsTheDependency proves that a reference to
// the unindexed address of a counted resource is an edge from each planned
// instance, not from the configuration address.
func TestDecodeCountedResourceExpandsTheDependency(t *testing.T) {
	t.Parallel()

	plan := `{
	  "format_version": "1.0",
	  "resource_changes": [
	    {"address": "aws_instance.web[0]", "mode": "managed",
	     "change": {"actions": ["delete", "create"]}},
	    {"address": "aws_instance.web[1]", "mode": "managed", "change": {"actions": ["update"]}},
	    {"address": "aws_instance.app", "mode": "managed", "change": {"actions": ["update"]}}
	  ],
	  "configuration": {
	    "root_module": {
	      "resources": [
	        {"address": "aws_instance.web", "mode": "managed", "count_expression": {}},
	        {"address": "aws_instance.app", "mode": "managed",
	         "expressions": {"ips": {"references": ["aws_instance.web.private_ip"]}}}
	      ]
	    }
	  }
	}`

	graph := decodePlan(t, plan)

	if !graph.Provable() {
		t.Fatal("the graph of a counted resource is not provable, want a provable graph")
	}

	reads := graph.Reads()
	for _, want := range []string{"aws_instance.web[0]", "aws_instance.web[1]"} {
		if !slices.Contains(reads, want) {
			t.Fatalf("Reads() = %v, want a read of %s", reads, want)
		}
	}
}

// TestDecodeCountedStateDependencyExpandsTheDependency proves that a state
// dependency on the unindexed address of a counted resource is an edge from
// each planned instance of the reader and to each planned instance of the
// dependency.
func TestDecodeCountedStateDependencyExpandsTheDependency(t *testing.T) {
	t.Parallel()

	plan := `{
	  "format_version": "1.0",
	  "resource_changes": [
	    {"address": "aws_instance.web[0]", "mode": "managed",
	     "change": {"actions": ["delete", "create"]}},
	    {"address": "aws_instance.web[1]", "mode": "managed", "change": {"actions": ["update"]}},
	    {"address": "aws_instance.app[0]", "mode": "managed", "change": {"actions": ["update"]}},
	    {"address": "aws_instance.app[1]", "mode": "managed", "change": {"actions": ["update"]}}
	  ],
	  "prior_state": {
	    "values": {
	      "root_module": {
	        "resources": [
	          {"address": "aws_instance.web", "instances": [{"index_key": 0}, {"index_key": 1}]},
	          {"address": "aws_instance.app", "dependencies": ["aws_instance.web"],
	           "instances": [{"index_key": 0}, {"index_key": 1}]}
	        ]
	      }
	    }
	  }
	}`

	graph := decodePlan(t, plan)

	if !graph.Provable() {
		t.Fatal("the graph of a counted state dependency is not provable, want a provable graph")
	}

	reads := graph.Reads()
	for _, want := range []string{"aws_instance.web[0]", "aws_instance.web[1]"} {
		if !slices.Contains(reads, want) {
			t.Fatalf("Reads() = %v, want a read of %s", reads, want)
		}
	}

	other := decodePlan(t, planOfOtherResource)
	if res := reviewrequest.ProveReplaceDisjoint(graph, other); !res.Disjoint {
		t.Fatalf("ProveReplaceDisjoint(a, b) = %+v, want disjoint", res)
	}
}

// TestDecodeUnchangedPriorStateDependency proves that the dependency of two
// unchanged prior-state resources decodes: the decoder records the
// dependency as a read when it knows it.
func TestDecodeUnchangedPriorStateDependency(t *testing.T) {
	t.Parallel()

	plan := `{
	  "format_version": "1.0",
	  "resource_changes": [
	    {"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}
	  ],
	  "prior_state": {
	    "values": {
	      "root_module": {
	        "resources": [
	          {"address": "aws_instance.web", "instances": [{}]},
	          {"address": "aws_instance.app", "dependencies": ["aws_instance.web"], "instances": [{}]}
	        ]
	      }
	    }
	  }
	}`

	graph := decodePlan(t, plan)
	if !graph.Provable() {
		t.Fatal("the graph with two unchanged resources is not provable, want a provable graph")
	}

	if !slices.Contains(graph.Reads(), "aws_instance.web") {
		t.Fatalf("Reads() = %v, want a read of aws_instance.web", graph.Reads())
	}
}

// TestDecodeUnchangedReaderIsInTheClosure proves that a reader that the plan
// does not change enters the graph, so the closure test sees it.
func TestDecodeUnchangedReaderIsInTheClosure(t *testing.T) {
	t.Parallel()

	plan := `{
	  "format_version": "1.0",
	  "resource_changes": [
	    {"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["delete", "create"]}},
	    {"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}
	  ],
	  "configuration": {
	    "root_module": {
	      "resources": [
	        {"address": "aws_instance.app", "mode": "managed",
	         "expressions": {"ip": {"references": ["aws_instance.web.private_ip"]}}}
	      ]
	    }
	  }
	}`

	graph := decodePlan(t, plan)
	if !graph.Provable() {
		t.Fatal("the graph with an unchanged reader is not provable, want a provable graph")
	}

	if !slices.Contains(graph.Reads(), "aws_instance.web") {
		t.Fatalf("Reads() = %v, want the reader of aws_instance.web", graph.Reads())
	}

	other := decodePlan(t, planOfOtherResource)
	if res := reviewrequest.ProveReplaceDisjoint(graph, other); res.Disjoint {
		t.Fatalf("ProveReplaceDisjoint(a, b) = %+v, want a conflict", res)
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
			plan: `{"format_version": "99.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "an unknown resource mode",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "strange",
				 "change": {"actions": ["update"]}},
				{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "an unknown action",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["explode"]}},
				{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "a replace of two deletes",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["delete", "delete"]}},
				{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "a replace of two creates",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["create", "create"]}},
				{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "a replace of an update and a create",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update", "create"]}},
				{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "an action list with three actions",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["create", "delete", "update"]}},
				{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "an action list with no action",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": []}},
				{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "an action list with two updates",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update", "update"]}},
				{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "an address with a newline",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web\nwebserver", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "an address with a path escape",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "../aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "a reference cycle",
			plan: `{"format_version": "1.0",
				"resource_changes": [
					{"address": "aws_instance.a", "mode": "managed", "change": {"actions": ["update"]}},
					{"address": "aws_instance.b", "mode": "managed", "change": {"actions": ["update"]}}],
				"prior_state": {"values": {"root_module": {"resources": [
					{"address": "aws_instance.a", "dependencies": ["aws_instance.b"]},
					{"address": "aws_instance.b", "dependencies": ["aws_instance.a"]}]}}}}`,
			want: outcomeError,
		},
		{
			name: "duplicate operations",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}},
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "an edge to an unknown address",
			plan: `{"format_version": "1.0",
				"resource_changes": [{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}}],
				"prior_state": {"values": {"root_module": {"resources": [
					{"address": "aws_instance.web", "dependencies": ["aws_instance.missing"]}]}}}}`,
			want: outcomeUnprovable,
		},
		{
			name: "a module output with no resolution",
			plan: `{"format_version": "1.0",
				"resource_changes": [
					{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["delete", "create"]}},
					{"address": "aws_instance.app", "mode": "managed", "change": {"actions": ["update"]}}],
				"configuration": {"root_module": {"resources": [
					{"address": "aws_instance.app",
					 "expressions": {"web": {"references": ["module.app.output"]}}}]}}}`,
			want: outcomeUnprovable,
		},
		{
			name: "a reference above the length limit",
			plan: hostileReferencePlan("aws_instance.web." + strings.Repeat("a", 500)),
			want: outcomeUnprovable,
		},
		{
			name: "a reference with a path escape",
			plan: hostileReferencePlan("aws_instance.web..private_ip"),
			want: outcomeUnprovable,
		},
		{
			name: "a reference with a hidden character",
			plan: hostileReferencePlan("aws_instance.web.private\u200b_ip"),
			want: outcomeUnprovable,
		},
		{
			name: "a plan that is not valid UTF-8",
			plan: "{\"format_version\": \"1.0\", \"resource_changes\": [{\"address\": \"aws_instance.we\xffb\"," +
				" \"change\": {\"actions\": [\"update\"]}}]}",
			want: outcomeError,
		},
		{
			name: "a data source change",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "data.aws_ami.web", "mode": "data", "change": {"actions": ["read"]}},
				{"address": "aws_s3_bucket.logs", "mode": "managed",
				 "change": {"actions": ["update"]}}]}`,
			want: outcomeUnprovable,
		},
		{
			name: "a moved resource with a previous address",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "previous_address": "aws_instance.old",
				 "change": {"actions": ["update"]}},
				{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeUnprovable,
		},
		{
			name: "an imported resource",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed",
				 "change": {"actions": ["update"], "importing": {"id": "i-1"}}},
				{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}]}`,
			want: outcomeUnprovable,
		},
		{
			name: "a deposed resource change",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "deposed": "00000001",
				 "change": {"actions": ["delete"]}},
				{"address": "aws_s3_bucket.logs", "mode": "managed",
				 "change": {"actions": ["update"]}}]}`,
			want: outcomeUnprovable,
		},
		{
			name: "a resource change with no mode",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "change": {"actions": ["update"]}}]}`,
			want: outcomeError,
		},
		{
			name: "a drifted resource",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}},
				{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}],
				"resource_drift": [{"address": "aws_s3_bucket.logs", "mode": "managed",
				 "change": {"actions": ["update"]}}]}`,
			want: outcomeUnprovable,
		},
		{
			name: "a drifted resource with no address",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}}],
				"resource_drift": [{"mode": "managed"}]}`,
			want: outcomeError,
		},
		{
			name: "a drift that is not a list",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}}],
				"resource_drift": {"address": "aws_instance.web"}}`,
			want: outcomeError,
		},
		{
			name: "a state instance with a key that is not valid",
			plan: `{"format_version": "1.0", "resource_changes": [
				{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}}],
				"prior_state": {"values": {"root_module": {"resources": [
					{"address": "aws_instance.web", "instances": [{"index_key": [1]}]}]}}}}`,
			want: outcomeError,
		},
		{
			name: "a deeply nested expression",
			plan: nestedExpressionPlan(70),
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

// hostileReferencePlan returns a plan whose configuration resource app holds
// the reference in one expression.
func hostileReferencePlan(reference string) string {
	return `{"format_version": "1.0",
		"resource_changes": [
			{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["delete", "create"]}},
			{"address": "aws_instance.app", "mode": "managed", "change": {"actions": ["update"]}}],
		"configuration": {"root_module": {"resources": [
			{"address": "aws_instance.app",
			 "expressions": {"web": {"references": [` + strconv.Quote(reference) + `]}}}]}}}`
}

// nestedExpressionPlan returns a plan whose configuration expression nests
// depth times around one reference.
func nestedExpressionPlan(depth int) string {
	nested := strings.Repeat(`{"a":`, depth) +
		`{"references": ["aws_instance.web.private_ip"]}` + strings.Repeat(`}`, depth)

	return `{"format_version": "1.0",
		"resource_changes": [
			{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["delete", "create"]}},
			{"address": "aws_instance.app", "mode": "managed", "change": {"actions": ["update"]}}],
		"configuration": {"root_module": {"resources": [
			{"address": "aws_instance.app", "expressions": ` + nested + `}]}}}`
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
		if err != nil {
			t.Fatalf("Decode() error = %v, want a graph that is not provable", err)
		}

		if graph.Provable() {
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
