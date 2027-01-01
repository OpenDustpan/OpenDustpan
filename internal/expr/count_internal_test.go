package expr

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	exprlang "github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/profile"
)

const (
	countedItems = 1000
	// smallBudget is below the work of each expression of countedSources, and
	// far above the work of an operation that counts one unit for each call.
	smallBudget = 500
)

// countedSources are expressions that each read all of one large value. Each has
// one counted operation, so no other count can end the run in its place.
func countedSources() []string {
	return []string{
		"values.none in values.list",
		"values.none not in values.list",
		"values.text in values.object",
		"values.list == values.same",
		"values.list != values.same",
		"[values.list] == [values.same]",
		"values.nested == values.nestedSame",
		"values.object == values.objectSame",
		"values.text == values.textSame",
		"values.text < values.textSame",
		"values.text > values.textSame",
		"values.text <= values.textSame",
		"values.text >= values.textSame",
		"len(values.text)",
		"int(values.digits)",
		"float(values.digits)",
		"max(values.list)",
		"min(values.list)",
		"mean(values.list)",
		"median(values.list)",
		"max(1, values.list)",
		"sum(values.list)",
		"count(values.flags)",
		"all(values.list, true)",
		"any(values.list, false)",
		"none(values.list, false)",
		"one(values.list, false)",
		"filter(values.list, false)",
		"map(values.list, 1)",
		"find(values.list, false)",
		"findIndex(values.list, false)",
		"findLast(values.list, false)",
		"findLastIndex(values.list, false)",
		"count(values.list, true)",
		"sum(values.list, 1)",
		"len(filter(values.list, true))",
		"sum(map(values.list, 1))",
		"values.list | count(true)",
		// A list that holds one list many times: more work than the size of the
		// environment.
		"max(map(values.few, values.part))",
		"values.partOther in map(values.few, values.part)",
	}
}

func countedValues() map[string]any {
	numbers := func(n int, last float64) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = float64(1)
		}

		out[n-1] = last

		return out
	}

	object := func() map[string]any { return map[string]any{"a": map[string]any{"b": numbers(countedItems, 1)}} }
	flags := make([]any, countedItems)

	for i := range flags {
		flags[i] = true
	}

	return map[string]any{
		"none": float64(-1), "few": numbers(20, 1), "part": numbers(100, 1), "partOther": numbers(100, 2),
		"list": numbers(countedItems, 1), "same": numbers(countedItems, 1), "flags": flags,
		"nested": []any{[]any{numbers(countedItems, 1)}}, "nestedSame": []any{[]any{numbers(countedItems, 1)}},
		"object": object(), "objectSame": object(),
		"text": strings.Repeat("a", countedItems), "textSame": strings.Clone(strings.Repeat("a", countedItems)),
		"digits": strings.Repeat("0", countedItems) + "7",
	}
}

// runCounted runs source with the budget left and with a run that ends when
// alive returns an error.
func runCounted(t *testing.T, source string, values map[string]any, left int, alive func() error) (any, error) {
	t.Helper()

	env := map[string]any{valueEnvKey: values}
	m := newMeter(alive)
	m.left = left

	prog, err := compileValues(source, env, m)
	if err != nil {
		t.Fatalf("compileValues(%s) = %v", source, err)
	}

	machine := vm.VM{Stack: nil, Scopes: nil, Variables: nil, MemoryBudget: 2 * countedItems}

	out, err := machine.Run(prog, env)
	if err != nil {
		return nil, clip(err)
	}

	return out, nil
}

func running() error { return nil }

// TestEachOperationCountsItsItems checks each operation alone: it ends at a
// budget that is below its work, it ends when the run has no more time, and
// with the complete budget it gives the answer of the library.
func TestEachOperationCountsItsItems(t *testing.T) {
	t.Parallel()

	values := countedValues()

	for _, source := range countedSources() {
		t.Run(source, func(t *testing.T) {
			t.Parallel()

			if out, err := runCounted(t, source, values, smallBudget, running); !errors.Is(err, errWork) {
				t.Errorf("with %d units = %v, %v, want the work budget error", smallBudget, out, err)
			}

			// The time ends after the first counts, inside the operation.
			calls := 0
			ending := func() error {
				calls++
				if calls > 1 {
					return context.DeadlineExceeded
				}

				return nil
			}

			out, err := runCounted(t, source, values, MaxWorkUnits, ending)
			if calls > 2 || (calls == 2 && !errors.Is(err, errAlive)) {
				t.Errorf("after the time limit = %v, %v and %d counts, want the end at the second count",
					out, err, calls)
			}

			wantLibraryAnswer(t, source, values)
		})
	}
}

// wantLibraryAnswer checks that source gives the answer that the library gives
// with no rewrite.
func wantLibraryAnswer(t *testing.T, source string, values map[string]any) {
	t.Helper()

	want, err := exprlang.Eval(source, map[string]any{valueEnvKey: values})
	if err != nil {
		t.Fatalf("the library: %v", err)
	}

	got, err := runCounted(t, source, values, MaxWorkUnits, running)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %v (%T), %v, want %v (%T)", source, got, got, err, want, want)
	}
}

// TestCountedOperatorsKeepTheirAnswer compares the counted operators with the
// library for values of different types.
func TestCountedOperatorsKeepTheirAnswer(t *testing.T) {
	t.Parallel()

	values := map[string]any{
		"int": 1, "float": 1.0, "two": 2.0, "text": "b", "textA": "a", "yes": true, "null": nil,
		"list": []any{1.0, "b", nil, []any{1.0}}, "ints": []any{1, "b", nil, []any{1}}, "empty": []any{},
		"object": map[string]any{"b": 1.0, "c": []any{1.0}}, "objectInt": map[string]any{"b": 1, "c": []any{1.0}},
		"short": map[string]any{"b": 1.0}, "other": map[string]any{"b": 1.0, "d": nil},
	}

	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, "values."+name)
	}

	names = append(names, "values.missing", "[1, 2]", `["b"]`)

	for _, a := range names {
		for _, b := range names {
			wantLibraryAnswer(t, a+" == "+b, values)
			wantLibraryAnswer(t, a+" != "+b, values)
			wantLibraryAnswer(t, a+" in [values.list, values.object, "+b+"]", values)
		}

		wantLibraryAnswer(t, a+" in values.list", values)
		wantLibraryAnswer(t, a+" not in values.ints", values)
	}

	for _, op := range []string{"<", ">", "<=", ">="} {
		wantLibraryAnswer(t, "values.text "+op+" values.textA", values)
		wantLibraryAnswer(t, "values.int "+op+" values.two", values)
		wantLibraryAnswer(t, "values.float "+op+" values.int", values)
	}

	for _, source := range []string{
		`values.text in values.object`, `values.textA not in values.object`, `values.text in values.missing`,
		`filter(values.list, # == values.float)`, `map(values.object.c, # + 1)[0]`, `len(values.list)`,
		`len("é" + values.text)`, `values.int == 1 && values.text != ""`, `values.text in ["a", "b"]`,
		`first(filter(values.list, # != nil))`, `count(values.list, # == nil) > 0`,
	} {
		wantLibraryAnswer(t, source, values)
	}
}

// TestCountedRequest checks the compare of the request of a rule, which is a
// struct.
func TestCountedRequest(t *testing.T) {
	t.Parallel()

	e, err := NewWithTimeout(NewLimiter(), time.Minute)
	if err != nil {
		t.Fatalf("NewWithTimeout() = %v", err)
	}

	env := &selfservice.Env{Value: nil, Inputs: nil, Usage: nil, Input: nil, Request: schema().Request}
	env.Request.Requester.Groups = make([]string, selfservice.MaxEnvGroups)

	if got, err := e.Bool(t.Context(), "request == request", env); err != nil || !got {
		t.Fatalf("request == request = %v, %v, want true", got, err)
	}

	m := newMeter(running)
	m.left = selfservice.MaxEnvGroups

	if _, err := m.equal(env.Request, env.Request); !errors.Is(err, errWork) {
		t.Fatalf("the compare of %d groups = %v, want the work budget error", selfservice.MaxEnvGroups, err)
	}
}

// TestEvalNamesTheWorkBudget checks that an open can tell an expression above
// the work budget from an expression that is wrong. The error quotes no value.
func TestEvalNamesTheWorkBudget(t *testing.T) {
	t.Parallel()

	e, err := NewWithTimeout(NewLimiter(), time.Minute)
	if err != nil {
		t.Fatalf("NewWithTimeout() = %v", err)
	}

	list := make([]any, 5*countedItems)
	for i := range list {
		list[i] = "s3cr3t"
	}

	_, err = e.Eval(t.Context(), "any(values.list, values.list == values.other)",
		map[string]any{"list": list, "other": append(list[1:len(list):len(list)], "end")})
	if !errors.Is(err, profile.ErrLimit) || strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("Eval() = %v, want ErrLimit with no value", err)
	}

	if len(e.limiter.slots) != 0 {
		t.Fatalf("%d slots are in use after the run, want 0", len(e.limiter.slots))
	}
}
