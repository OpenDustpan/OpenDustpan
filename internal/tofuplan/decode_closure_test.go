package tofuplan_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/reviewrequest"
)

// planOfLogs is a plan that updates only one unrelated bucket.
const planOfLogs = `{"format_version": "1.0", "resource_changes": [
	{"address": "aws_s3_bucket.logs", "mode": "managed", "change": {"actions": ["update"]}}]}`

// requireConflict fails the test when the two graphs are proven disjoint.
func requireConflict(t *testing.T, a, b reviewrequest.PlanGraph, reason string) {
	t.Helper()

	res := reviewrequest.ProveReplaceDisjoint(a, b)
	if res.Disjoint {
		t.Fatalf("ProveReplaceDisjoint() = %+v, want a conflict", res)
	}

	if reason != "" && res.Reason != reason {
		t.Fatalf("reason = %q, want %q", res.Reason, reason)
	}
}

// TestDecodeNoOpReaderIsInTheClosure proves that a reader that the plan does
// not change is in the closure of a replaced resource. Plan A replaces web and
// updates app[0]. app[1] is a no-op that depends on web. Plan B updates logs.
func TestDecodeNoOpReaderIsInTheClosure(t *testing.T) {
	t.Parallel()

	plan := `{"format_version": "1.0",
	  "resource_changes": [
	    {"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["delete", "create"]}},
	    {"address": "aws_instance.app[0]", "mode": "managed", "change": {"actions": ["update"]}},
	    {"address": "aws_instance.app[1]", "mode": "managed", "change": {"actions": ["no-op"]}}],
	  "prior_state": {"values": {"root_module": {"resources": [
	    {"address": "aws_instance.web", "instances": [{}]},
	    {"address": "aws_instance.app", "dependencies": ["aws_instance.web"],
	     "instances": [{"index_key": 0}, {"index_key": 1}]}]}}}}`

	a := decodePlan(t, plan)
	if !a.Provable() {
		t.Fatal("Decode() = a graph that is not provable, want a provable graph that the closure test refuses")
	}

	requireConflict(t, a, decodePlan(t, planOfLogs), reviewrequest.ReasonClosureNotInWriteSet)
}

// TestDecodePriorStateInstanceIsInTheClosure proves that an instance that only
// the prior state names is a reader of a replaced resource. The plan holds no
// resource change for app[1].
func TestDecodePriorStateInstanceIsInTheClosure(t *testing.T) {
	t.Parallel()

	plan := `{"format_version": "1.0",
	  "resource_changes": [
	    {"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["delete", "create"]}},
	    {"address": "aws_instance.app[0]", "mode": "managed", "change": {"actions": ["update"]}}],
	  "prior_state": {"values": {"root_module": {"resources": [
	    {"address": "aws_instance.web", "instances": [{}]},
	    {"address": "aws_instance.app", "dependencies": ["aws_instance.web"],
	     "instances": [{"index_key": 0}, {"index_key": "second"}]}]}}}}`

	requireConflict(t, decodePlan(t, plan), decodePlan(t, planOfLogs), reviewrequest.ReasonClosureNotInWriteSet)
}

// TestDecodeConfigurationReaderNoOpInstanceIsInTheClosure proves that the
// no-op instance of a counted resource that reads a replaced resource through
// the configuration is in the closure.
func TestDecodeConfigurationReaderNoOpInstanceIsInTheClosure(t *testing.T) {
	t.Parallel()

	plan := `{"format_version": "1.0",
	  "resource_changes": [
	    {"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["delete", "create"]}},
	    {"address": "aws_instance.app[0]", "mode": "managed", "change": {"actions": ["update"]}},
	    {"address": "aws_instance.app[1]", "mode": "managed", "change": {"actions": ["no-op"]}}],
	  "configuration": {"root_module": {"resources": [
	    {"address": "aws_instance.app", "mode": "managed",
	     "expressions": {"ip": {"references": ["aws_instance.web.private_ip"]}}}]}}}`

	requireConflict(t, decodePlan(t, plan), decodePlan(t, planOfLogs), reviewrequest.ReasonClosureNotInWriteSet)
}

// TestDecodeCountedReadWithNoIndexMeetsTheInstance proves, at the closure of
// the decoder, that a reference to the unindexed address of a counted resource
// names each known instance, also an instance that the plan does not change.
func TestDecodeCountedReadWithNoIndexMeetsTheInstance(t *testing.T) {
	t.Parallel()

	plan := `{"format_version": "1.0",
	  "resource_changes": [
	    {"address": "aws_instance.web[0]", "mode": "managed", "change": {"actions": ["no-op"]}},
	    {"address": "aws_instance.web[1]", "mode": "managed", "change": {"actions": ["no-op"]}},
	    {"address": "aws_instance.app", "mode": "managed", "change": {"actions": ["update"]}}],
	  "configuration": {"root_module": {"resources": [
	    {"address": "aws_instance.app", "mode": "managed",
	     "expressions": {"ip": {"references": ["aws_instance.web.private_ip"]}}}]}}}`

	graph := decodePlan(t, plan)
	reads := graph.Reads()

	for _, want := range []string{"aws_instance.web[0]", "aws_instance.web[1]"} {
		if !slices.Contains(reads, want) {
			t.Fatalf("Reads() = %v, want a read of %s", reads, want)
		}
	}
}

// TestDecodeBareRelevantAttributeMeetsTheInstance proves that a plan that
// reads the unindexed address of a counted resource conflicts with a plan that
// replaces one instance of it.
func TestDecodeBareRelevantAttributeMeetsTheInstance(t *testing.T) {
	t.Parallel()

	reader := `{"format_version": "1.0",
	  "resource_changes": [
	    {"address": "aws_instance.app", "mode": "managed", "change": {"actions": ["update"]}}],
	  "relevant_attributes": [{"resource": "aws_instance.web", "attribute": ["id"]}]}`
	replacer := `{"format_version": "1.0",
	  "resource_changes": [
	    {"address": "aws_instance.web[0]", "mode": "managed", "change": {"actions": ["delete", "create"]}}]}`

	a := decodePlan(t, reader)
	b := decodePlan(t, replacer)

	requireConflict(t, a, b, reviewrequest.ReasonClosureReachesOtherPlan)
	requireConflict(t, b, a, reviewrequest.ReasonClosureReachesOtherPlan)
}

// TestDecodeDriftIsUnprovable proves that a plan with a drifted resource is
// not provable, also when the drift names a resource that the plan does not
// change.
func TestDecodeDriftIsUnprovable(t *testing.T) {
	t.Parallel()

	for _, address := range []string{"aws_instance.web", "aws_instance.other", "module.net.aws_vpc.main"} {
		plan := `{"format_version": "1.0",
		  "resource_changes": [
		    {"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}}],
		  "resource_drift": [
		    {"address": "` + address + `", "mode": "managed", "change": {"actions": ["update"]}}]}`

		if graph := decodePlan(t, plan); graph.Provable() {
			t.Fatalf("Decode() with drift of %s = a provable graph, want a graph that is not provable", address)
		}
	}
}

// TestDecodeLimits proves the limit of resource changes, of references and of
// edges: a plan at the limit decodes, and a plan above it is refused.
func TestDecodeLimits(t *testing.T) {
	t.Parallel()

	t.Run("resource changes", func(t *testing.T) {
		t.Parallel()

		decodePlan(t, changesPlan(10_000))

		_, err := tofuplan.Decode(strings.NewReader(changesPlan(10_001)), tofuplan.MaxPlanBytes)
		if !errors.Is(err, tofuplan.ErrPlanTooLarge) {
			t.Fatalf("Decode() error = %v, want ErrPlanTooLarge", err)
		}
	})

	t.Run("references", func(t *testing.T) {
		t.Parallel()

		decodePlan(t, referencesPlan(100_000))

		_, err := tofuplan.Decode(strings.NewReader(referencesPlan(100_001)), tofuplan.MaxPlanBytes)
		if !errors.Is(err, tofuplan.ErrPlanTooLarge) {
			t.Fatalf("Decode() error = %v, want ErrPlanTooLarge", err)
		}
	})

	t.Run("dependency edges", func(t *testing.T) {
		t.Parallel()

		// 450 readers of 450 instances give 202 500 edges, above the limit.
		_, err := tofuplan.Decode(strings.NewReader(edgesPlan(450)), tofuplan.MaxPlanBytes)
		if !errors.Is(err, tofuplan.ErrPlanTooLarge) {
			t.Fatalf("Decode() error = %v, want ErrPlanTooLarge", err)
		}

		decodePlan(t, edgesPlan(100))
	})

	t.Run("drift", func(t *testing.T) {
		t.Parallel()

		var b strings.Builder

		b.WriteString(`{"format_version": "1.0", "resource_changes": [
			{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}}],
			"resource_drift": [`)

		for i := range 10_001 {
			if i > 0 {
				b.WriteString(",")
			}

			fmt.Fprintf(&b, `{"address": "aws_instance.d%d"}`, i)
		}

		b.WriteString("]}")

		_, err := tofuplan.Decode(strings.NewReader(b.String()), tofuplan.MaxPlanBytes)
		if !errors.Is(err, tofuplan.ErrPlanTooLarge) {
			t.Fatalf("Decode() error = %v, want ErrPlanTooLarge", err)
		}
	})
}

// TestDecodeLargePlanIsFast proves that a plan with 8000 changes in one chain
// of dependencies decodes in under one second. The decoder builds its map of
// instances one time, so the time is not quadratic.
func TestDecodeLargePlanIsFast(t *testing.T) {
	t.Parallel()

	const count = 8000

	var b strings.Builder

	b.WriteString(`{"format_version": "1.0", "resource_changes": [`)

	for i := range count {
		if i > 0 {
			b.WriteString(",")
		}

		action := `"update"`
		if i == 0 {
			action = `"delete", "create"`
		}

		fmt.Fprintf(&b, `{"address": "aws_instance.n%d", "mode": "managed", "change": {"actions": [%s]}}`, i, action)
	}

	b.WriteString(`], "configuration": {"root_module": {"resources": [`)

	for i := 1; i < count; i++ {
		if i > 1 {
			b.WriteString(",")
		}

		fmt.Fprintf(&b, `{"address": "aws_instance.n%d", "mode": "managed",
			"expressions": {"x": {"references": ["aws_instance.n%d.id"]}}}`, i, i-1)
	}

	b.WriteString("]}}}")

	// The test guards the CPU cost of the decoder. A clock port cannot measure CPU time.
	// nosemgrep: semgrep.tests-no-wall-clock -- CPU cost guard, see above
	start := time.Now()

	graph, err := tofuplan.Decode(strings.NewReader(b.String()), tofuplan.MaxPlanBytes)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}

	// The limit is one second. The race detector slows the code, so the limit
	// grows by raceSlowdown when it runs.
	limit := time.Second * raceSlowdown

	// nosemgrep: semgrep.tests-no-wall-clock, semgrep.tests-no-wall-clock-assertion -- 8x margin
	if elapsed := time.Since(start); elapsed > limit {
		t.Fatalf("Decode() of %d changes took %v, want under %v", count, elapsed, limit)
	}

	if len(graph.Operations()) != count {
		t.Fatalf("Operations() = %d, want %d", len(graph.Operations()), count)
	}
}

// changesPlan returns a plan with count updates of separate resources.
func changesPlan(count int) string {
	var b strings.Builder

	b.WriteString(`{"format_version": "1.0", "resource_changes": [`)

	for i := range count {
		if i > 0 {
			b.WriteString(",")
		}

		fmt.Fprintf(&b, `{"address": "aws_instance.n%d", "mode": "managed", "change": {"actions": ["update"]}}`, i)
	}

	b.WriteString("]}")

	return b.String()
}

// referencesPlan returns a plan with count references from app to web.
func referencesPlan(count int) string {
	refs := strings.TrimSuffix(strings.Repeat(`"aws_instance.web.id",`, count), ",")

	return `{"format_version": "1.0", "resource_changes": [
		{"address": "aws_instance.web", "mode": "managed", "change": {"actions": ["update"]}},
		{"address": "aws_instance.app", "mode": "managed", "change": {"actions": ["update"]}}],
		"configuration": {"root_module": {"resources": [
			{"address": "aws_instance.app", "mode": "managed",
			 "expressions": {"x": {"references": [` + refs + `]}}}]}}}`
}

// edgesPlan returns a plan where each of count instances of app reads each of
// count instances of web.
func edgesPlan(count int) string {
	var b strings.Builder

	b.WriteString(`{"format_version": "1.0", "resource_changes": [`)

	for i := range count {
		if i > 0 {
			b.WriteString(",")
		}

		fmt.Fprintf(&b, `{"address": "aws_instance.web[%d]", "mode": "managed", "change": {"actions": ["update"]}},`, i)
		fmt.Fprintf(&b, `{"address": "aws_instance.app[%d]", "mode": "managed", "change": {"actions": ["update"]}}`, i)
	}

	b.WriteString(`], "configuration": {"root_module": {"resources": [
		{"address": "aws_instance.app", "mode": "managed",
		 "expressions": {"x": {"references": ["aws_instance.web.id"]}}}]}}}`)

	return b.String()
}

// TestResolveReferenceRefusesHostileText sends hostile references straight to
// the resolver, as if Decode did not check the plan first.
func TestResolveReferenceRefusesHostileText(t *testing.T) {
	t.Parallel()

	for name, reference := range map[string]string{
		"an invalid byte":     "aws_instance.web\xff",
		"a hidden character":  "aws_instance.web\u202e",
		"a parent step":       "aws_instance..web",
		"an empty reference":  "",
		"a nul byte":          "aws_instance.web\x00",
		"a very long address": "aws_instance." + strings.Repeat("a", 5000),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if address, unresolved := tofuplan.ResolveForTest(reference); !unresolved {
				t.Fatalf("ResolveForTest(%q) = %q, want unresolved", reference, address)
			}
		})
	}
}
