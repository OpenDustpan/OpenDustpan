package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/expr"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestOpenKeepsTheMarkOfEachRead opens expressions that hide a read of a
// secret from a scan of the text. Each result must be marked secret. A row
// fails when the open finds the reads in another way than the syntax tree, or
// when it does not carry the mark of a computed map to a part of it.
func TestOpenKeepsTheMarkOfEachRead(t *testing.T) {
	t.Parallel()

	for name, own := range map[string]string{
		"a part of a computed map":     "  copy: ${values.db}\n  out: ${values.copy.password}\n",
		"a comment with a quote":       "  out: ${/* \" */ values.db.password /* \" */}\n",
		"a raw string with a slash":    "  out: ${`\\` + values.db.password + `\\`}\n",
		"white space before a member":  "  out: ${values . db . password}\n",
		"an index that is computed":    "  out: '${values.db[\"pass\" + \"word\"]}'\n",
		"an optional member":           "  out: ${values?.db?.password}\n",
		"a function on all the values": "  out: '${get(get(values, \"db\"), \"password\")}'\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "root", docWithSecret()+own)

			_, data := openRef(t, fx)

			if text, ok := data.Values["out"].(string); !ok || !strings.Contains(text, openSecret) {
				t.Fatalf("values[out] = %v, want the secret: the row must read it", data.Values["out"])
			}

			if !data.Secrets["out"] {
				t.Errorf("secrets = %v, want out marked secret", data.Secrets)
			}
		})
	}
}

// TestOpenKeepsTheMarkOfANull opens an expression that looks if a key is there. The key
// goes away when another expression, which reads a secret, computes null.
func TestOpenKeepsTheMarkOfANull(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "root", docWithSecret()+
		"  m: { z: 1, x: '${ values.db.password == \""+openSecret+"\" ? nil : 1 }' }\n"+
		"  out: '${ \"x\" in values.m }'\n")

	_, data := openRef(t, fx)

	if got, ok := data.Values["out"].(bool); !ok || got {
		t.Fatalf("values[out] = %v, want false: the row must see the secret", data.Values["out"])
	}

	if !data.Secrets["out"] {
		t.Errorf("secrets = %v, want out marked secret", data.Secrets)
	}
}

// TestOpenStopsAnExpressionThatGrows opens a small document whose expressions
// double a value again and again. The open must stop at the limit of the
// result. Without the budget of the open the last value has 2^40 parts, so the
// test does not end.
func TestOpenStopsAnExpressionThatGrows(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)

	var doc strings.Builder

	doc.WriteString("schemaVersion: 1\nvalues:\n  v0: " + strings.Repeat("a", 1<<10) + "\n")

	for n := range 40 {
		fmt.Fprintf(&doc, "  v%d: '${[values.v%d, values.v%d]}'\n", n+1, n, n)
	}

	createOpenProfile(t, fx, "root", doc.String())

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	_, err := fx.svc.Open(ctx, openActor("admin"), profile.OpenInput{
		Namespace: fx.ns, Ref: profile.RefByName("root"), Paths: nil, Consumer: profile.OpenConsumerAPI, Duration: 0,
	})
	if !errors.Is(err, profile.ErrLimit) || !strings.Contains(err.Error(), "computed values") {
		t.Fatalf("open error = %v, want ErrLimit of the computed values", err)
	}
}

// blindEvaluator finds no read, as an engine with a fault in Reads would.
type blindEvaluator struct{ profile.Evaluator }

func (blindEvaluator) Reads(string) ([][]string, error) { return nil, nil }

// TestOpenHidesAReadWithNoMark opens with an engine that does not report its
// reads. The expression must not see the secret: a value whose mark the open
// does not know never reaches it.
func TestOpenHidesAReadWithNoMark(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "root", docWithSecret()+"  out: ${values.db}\n")

	eval, err := expr.NewWithTimeout(expr.NewLimiter(), time.Minute)
	if err != nil {
		t.Fatalf("expr evaluator: %v", err)
	}

	svc := rebuildOpenService(t, fx, func(c *profile.Config) { c.Evaluator = blindEvaluator{Evaluator: eval} })

	opened, err := svc.Open(t.Context(), openActor("admin"), profile.OpenInput{
		Namespace: fx.ns, Ref: profile.RefByName("root"), Paths: nil, Consumer: profile.OpenConsumerAPI, Duration: 0,
	})
	if err != nil {
		return
	}

	data, err := svc.ReadSession(t.Context(), openActor("admin"), fx.ns, opened.SessionID, nil)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if text := fmt.Sprint(data.Values["out"]); strings.Contains(text, openSecret) {
		t.Errorf("values[out] = %s: a value with no known mark reached the expression", text)
	}
}

// TestOpenCountsANumberInTheBudget computes a list of numbers whose memory is
// larger than the limit, although its count is not.
func TestOpenCountsANumberInTheBudget(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)

	var doc strings.Builder

	doc.WriteString("schemaVersion: 1\nvalues:\n  v0: 0.1234567890123\n")

	for n := range 18 {
		fmt.Fprintf(&doc, "  v%d: '${[values.v%d, values.v%d]}'\n", n+1, n, n)
	}

	createOpenProfile(t, fx, "root", doc.String())

	_, err := openRoot(t, fx)
	if !errors.Is(err, profile.ErrLimit) || !strings.Contains(err.Error(), "computed values") {
		t.Errorf("open = %v, want ErrLimit of the computed values", err)
	}
}
