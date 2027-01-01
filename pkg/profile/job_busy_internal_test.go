package profile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// failingEvaluator fails the first runs with err.
type failingEvaluator struct {
	countingEvaluator

	err   error
	fails int
	runs  int
}

func (e *failingEvaluator) Eval(ctx context.Context, source string, values map[string]any) (Evaluation, error) {
	e.runs++
	if e.runs <= e.fails {
		return Evaluation{}, e.err
	}

	return e.countingEvaluator.Eval(ctx, source, values)
}

// TestLoadedServerIsNoWrongProfile proves that an expression that finds no free run
// waits, and that it gives the error of a server that is not available at the end of
// the time. The error of a wrong expression stays.
func TestLoadedServerIsNoWrongProfile(t *testing.T) {
	t.Parallel()

	const forever = 1 << 30

	busy := fmt.Errorf("%w: %w", ErrUnfinished, ErrEvaluatorBusy)
	slow := fmt.Errorf("%w: %w", ErrUnfinished, context.DeadlineExceeded)

	for name, row := range map[string]struct {
		err   error
		fails int
		want  error
		runs  int
	}{
		"busy for some time": {busy, 5, nil, 6},
		"busy to the end":    {busy, forever, namespace.ErrUnavailable, 0},
		"slow two times":     {slow, 2, nil, 3},
		"slow each time":     {slow, forever, ErrUnfinished, 3},
		"wrong":              {ErrReference, forever, ErrReference, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				engine := &failingEvaluator{
					calls: 0, err: row.err, fails: row.fails, runs: 0,
				}
				eval, root := workEval(t, engine, "values: {a: 1, b: '${ values.a }'}\n")
				eval.limit = time.Second

				_, err := eval.computeInTime(t.Context(), []fixedProfile{root})
				if !errors.Is(err, row.want) || row.runs != 0 && engine.runs != row.runs {
					t.Errorf("compute = %v after %d runs, want %v after %d", err, engine.runs, row.want, row.runs)
				}

				if errors.Is(row.want, namespace.ErrUnavailable) &&
					(errors.Is(err, ErrReference) || errors.Is(err, ErrLimit)) {
					t.Errorf("compute = %v, want no error of a rule", err)
				}
			})
		})
	}
}

// manyTexts answers a list of n texts.
type manyTexts struct {
	countingEvaluator

	n int
}

func (e *manyTexts) Eval(context.Context, string, map[string]any) (Evaluation, error) {
	out := make([]any, e.n)
	for i := range out {
		out[i] = fmt.Sprintf("text-%d", i)
	}

	return Evaluation{Value: out, Kind: EvalList}, nil
}

func TestLimitOfDerivedTexts(t *testing.T) {
	t.Parallel()

	for n, want := range map[int]error{maxDerivedTexts: nil, maxDerivedTexts + 1: ErrLimit} {
		eval, root := workEval(t, &manyTexts{calls: 0, n: n},
			"values: {a: {$secret: s3cret-value}, b: '${ values.a }'}\n")
		eval.secrets = func(context.Context, *jobRevision) (map[string]string, error) {
			return map[string]string{"a": "s3cret-value"}, nil
		}

		if _, err := eval.compute(t.Context(), []fixedProfile{root}); !errors.Is(err, want) {
			t.Errorf("compute of %d texts = %v, want %v", n, err, want)
		}
	}
}

// TestLimitOfDerivedTextsOfTheJob counts the texts of all expressions together.
func TestLimitOfDerivedTextsOfTheJob(t *testing.T) {
	t.Parallel()

	eval, root := workEval(t, &manyTexts{calls: 0, n: maxDerivedTexts/2 + 1},
		"values: {a: {$secret: s3cret-value}, b: '${ values.a }', c: '${ values.a }'}\n")
	eval.secrets = func(context.Context, *jobRevision) (map[string]string, error) {
		return map[string]string{"a": "s3cret-value"}, nil
	}

	if _, err := eval.compute(t.Context(), []fixedProfile{root}); !errors.Is(err, ErrLimit) {
		t.Errorf("compute = %v, want ErrLimit", err)
	}
}

// TestWorkOfDerivedTexts proves that the job pays for each text that it compares and
// for each mark that a read merges.
func TestWorkOfDerivedTexts(t *testing.T) {
	t.Parallel()

	const texts = 500

	eval, root := workEval(t, &manyTexts{calls: 0, n: texts},
		"values: {a: {$secret: s3cret-value}, b: '${ values.a }'}\n")
	eval.secrets = func(context.Context, *jobRevision) (map[string]string, error) {
		return map[string]string{"a": "s3cret-value"}, nil
	}

	trees, err := eval.compute(t.Context(), []fixedProfile{root})
	if err != nil {
		t.Fatal(err)
	}

	if used := MaxJobWork - eval.work; used < expressionWork+texts {
		t.Errorf("work = %d, want at least %d", used, expressionWork+texts)
	}

	// The leaf b has the secret and each of its texts.
	if cost := trees.values.readCost([]string{"b"}); cost != 1+1+texts {
		t.Errorf("readCost = %d, want %d", cost, 1+1+texts)
	}

	marks := noJobMarks()
	for range 2 {
		marks.add(trees.values.read([]string{"b"}).marks)
	}

	if len(marks.secrets) != 1+texts {
		t.Errorf("marks = %d, want each once: %d", len(marks.secrets), 1+texts)
	}
}

// TestReadPaysForItsMarks stops a read whose marks cost more than the job has left.
func TestReadPaysForItsMarks(t *testing.T) {
	t.Parallel()

	eval, root := workEval(t, nil, "values: {a: 1}\n")

	leaf := &jobLeaf{value: "x", marks: noJobMarks(), final: false, unknown: false, from: root}
	for range 100 {
		leaf.marks.put(&jobSecret{path: "k", from: root, access: "", text: "text", derived: true, exact: true})
	}

	tree := newJobNode()
	if err := tree.put([]string{"a"}, leaf); err != nil {
		t.Fatal(err)
	}

	o := ownValues{eval: eval, rev: eval.revisions[root.key()], tree: tree, pending: nil}

	eval.work = 100
	if _, err := o.read(t.Context(), []string{"a"}); !errors.Is(err, ErrLimit) {
		t.Errorf("read = %v, want ErrLimit", err)
	}
}

// TestFormsOfInvalidText proves that a text with an invalid byte has the form that a
// JSON decoder gives the tool.
func TestFormsOfInvalidText(t *testing.T) {
	t.Parallel()

	forms, err := formsOf("s3cr\xff-value")
	if err != nil || !slices.Contains(forms, "s3cr\ufffd-value") {
		t.Errorf("forms = %q, %v, want the replacement character", forms, err)
	}
}
