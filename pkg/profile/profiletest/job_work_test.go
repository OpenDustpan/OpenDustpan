package profiletest_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/expr"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestFixForUnitLimitsItsWork sends documents that cost much and give small
// results, so the size of the results does not stop them.
func TestFixForUnitLimitsItsWork(t *testing.T) {
	t.Parallel()

	var wide, many strings.Builder

	wide.WriteString("values:\n  m:\n")
	many.WriteString("values:\n  a: 1\n")

	for i := range 3000 {
		fmt.Fprintf(&wide, "    k%d: 1\n", i)
	}

	for i := range 1000 {
		fmt.Fprintf(&wide, "  x%d: '${ len(values.m) }'\n", i)
	}

	for i := range profile.MaxLeaves - 1 {
		fmt.Fprintf(&many, "  x%d: '${ 1 }'\n", i)
	}

	for name, row := range map[string]struct {
		doc    string
		copies int
		text   string
	}{
		"each expression reads a large map": {wide.String(), 1, "too many values"},
		"many small expressions":            {many.String(), 2, "too many values"},
		"a path that is too deep": {
			"values:\n" + secretDB + "  x: '${ values.db.password" + strings.Repeat(".a", 2000) + " }'\n", 1, "too large",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			for i := range row.copies {
				fx.save(t, fmt.Sprintf("p%d", i), row.doc)
			}

			start := time.Now()

			_, err := fx.svc.FixForUnit(t.Context(), fx.unit)
			if !errors.Is(err, profile.ErrLimit) || !strings.Contains(err.Error(), row.text) {
				t.Errorf("FixForUnit = %v after %s, want ErrLimit with %q", err, time.Since(start), row.text)
			}
		})
	}
}

// TestFixForUnitHidesAReadWithNoMark fixes profiles with an engine that does not
// report its reads. The expression must not see the value: it could be a secret
// whose mark the start does not know.
func TestFixForUnitHidesAReadWithNoMark(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "app", "values: {k: '1'}\nexports: {opentofu: {k: '${ int(values.k) }'}}\n")

	// With the reads, the expression computes.
	if _, err := fx.svc.FixForUnit(t.Context(), fx.unit); err != nil {
		t.Fatal(err)
	}

	eval, err := expr.NewWithTimeout(expr.NewLimiter(), expr.MaxTestTimeout)
	if err != nil {
		t.Fatal(err)
	}

	svc := rebuildOpenService(t, fx.openFixture, func(c *profile.Config) {
		c.Evaluator = blindEvaluator{Evaluator: eval}
	}, profile.WithJobs(fx.world, fx.world.LivePrincipal))

	if pins, err := svc.FixForUnit(t.Context(), fx.unit); !errors.Is(err, profile.ErrReference) {
		t.Errorf("FixForUnit = %+v, %v, want ErrReference: the expression saw a value with no mark", pins, err)
	}
}

// TestFixForUnitKeepsTheTextOfAValue stores a template that never ends. The error
// must not show the value to a person who may start a job and not read the profile.
func TestFixForUnitKeepsTheTextOfAValue(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "app", "values: {k: 'plain-value ${ /* ${ */ 1 }'}\n")

	_, err := fx.svc.FixForUnit(t.Context(), fx.unit)
	if !errors.Is(err, profile.ErrReference) || strings.Contains(err.Error(), "plain-value") {
		t.Errorf("FixForUnit = %v, want ErrReference with no text of the value", err)
	}
}
