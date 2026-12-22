package profile

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// countingEvaluator reads values.a in each expression, and counts the calls.
type countingEvaluator struct{ calls int }

func (e *countingEvaluator) Reads(string) ([][]string, error) {
	e.calls++

	return [][]string{{"a"}}, nil
}

func (e *countingEvaluator) Eval(context.Context, string, map[string]any) (Evaluation, error) {
	return Evaluation{Value: "x", Kind: EvalString}, nil
}

// workEval returns an evaluation of the documents, where each one imports the one
// before it, and the last document.
func workEval(t *testing.T, eval Evaluator, documents ...string) (*jobEval, fixedProfile) {
	t.Helper()

	var (
		svc  Service
		last fixedProfile
	)

	svc.evaluator = eval
	revisions := map[revisionKey]*jobRevision{}

	for i, text := range documents {
		doc, err := ParseDocument([]byte("schemaVersion: 1\n" + text))
		if err != nil {
			t.Fatal(err)
		}

		rev := &jobRevision{
			at:  fixedProfile{ID: ID(fmt.Sprintf("prf-%d", i)), Name: Name(fmt.Sprintf("p%d", i)), Revision: 1},
			doc: doc, imports: nil,
		}
		if i > 0 {
			rev.imports = []jobImport{{reference: string(last.Name), target: last}}
		}

		last = rev.at
		revisions[last.key()] = rev
	}

	return &jobEval{
		svc: &svc, revisions: revisions, secrets: nil, done: map[revisionKey]*jobTrees{}, path: nil,
		budget: MaxResultBytes, work: MaxJobWork, limit: time.Minute,
	}, last
}

// TestJobWorkCountsTheMerges computes profiles with no expression. Each level of
// the chain copies the values of the first profile again.
func TestJobWorkCountsTheMerges(t *testing.T) {
	t.Parallel()

	const values = "values: {a: 1, b: 2, c: 3}\n"

	e, root := workEval(t, nil, values, "", "")
	if _, err := e.computeInTime(t.Context(), []fixedProfile{root}); err != nil {
		t.Fatalf("a chain within the limit = %v, want nil", err)
	}

	// Three merges, each with the 3 values and the roots of the 2 trees.
	if used := MaxJobWork - e.work; used != 3*5 {
		t.Errorf("the merges cost %d, want %d", used, 3*5)
	}

	e, root = workEval(t, nil, values, "", "")
	e.work = 3*5 - 1

	if _, err := e.computeInTime(t.Context(), []fixedProfile{root}); !errors.Is(err, ErrLimit) {
		t.Errorf("a chain above the limit = %v, want ErrLimit", err)
	}
}

// TestJobTimeStopsMergesAndExpressions computes with no time left.
func TestJobTimeStopsMergesAndExpressions(t *testing.T) {
	t.Parallel()

	e, root := workEval(t, nil, "values: {a: 1}\n")
	e.limit = 0

	if _, err := e.computeInTime(t.Context(), []fixedProfile{root}); !errors.Is(err, ErrLimit) {
		t.Errorf("a merge with no time left = %v, want ErrLimit", err)
	}

	eval := &countingEvaluator{calls: 0}
	e, root = workEval(t, eval, "values: {a: 1, b: \"${values.a}\"}\n")
	e.limit = 0

	if _, err := e.computeInTime(t.Context(), []fixedProfile{root}); !errors.Is(err, ErrLimit) || eval.calls != 0 {
		t.Errorf("an expression with no time left = %v with %d calls, want ErrLimit with none", err, eval.calls)
	}
}

// TestJobWorkCountsThePendingValues reads one path in a profile with many values
// that wait. Each read compares the path with each of them.
func TestJobWorkCountsThePendingValues(t *testing.T) {
	t.Parallel()

	cost := func(n int) int {
		text := "values:\n  a: 1\n"
		for i := range n {
			text += fmt.Sprintf("  k%d: \"${values.a}\"\n", i)
		}

		e, root := workEval(t, &countingEvaluator{calls: 0}, text)
		if _, err := e.computeInTime(t.Context(), []fixedProfile{root}); err != nil {
			t.Fatal(err)
		}

		return MaxJobWork - e.work
	}

	// The cost of n expressions with no part for the waiting values: the
	// expression, the read, the value that it finds and the merge.
	const n = 160

	if got, plain := cost(n), n*(expressionWork+3)+3; got != plain+n*(n/16) {
		t.Errorf("%d expressions cost %d, want %d and %d for the waiting values", n, got, plain, n*(n/16))
	}
}
