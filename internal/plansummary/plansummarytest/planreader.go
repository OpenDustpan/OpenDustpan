// Package plansummarytest is the conformance suite of the readers of a stored
// plan.
package plansummarytest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"opendustpan.org/opendustpan/internal/plansummary"
)

// errPart is the error of a display part that a store refuses at its end.
var errPart = errors.New("the display part changed")

// PlanFixture is one stored plan of a tool, and what each reader must say
// about it.
type PlanFixture struct {
	Name string
	// Display is the readable part of the plan.
	Display []byte
	// Changes holds one text for each change, in order: the kind, a space and
	// the address.
	Changes []string
	// UnknownValues is the count of the unknown values of the plan.
	UnknownValues int
	// Masked holds "address path" of each value that Summarize must mask.
	Masked []string
	// Secrets holds texts of the plan that Summarize must never answer. Each
	// one is in Display.
	Secrets []string
}

// PlanFixtures are the plans of one tool. A suite needs a plan with a change
// of each kind that the tool has.
type PlanFixtures struct {
	Tool     string
	Readable []PlanFixture
	// Hostile holds plans that a reader can read, and whose Secrets have
	// marks that are missing or that do not fit. Changes is not checked.
	Hostile []PlanFixture
	// Unreadable holds a document for each name that is no complete plan of
	// the tool.
	Unreadable map[string][]byte
}

// RunPlanReader runs the suite of plansummary.PlanReader.
func RunPlanReader(t *testing.T, reader plansummary.PlanReader, fx PlanFixtures) {
	t.Helper()

	if got := reader.Tool(); got != fx.Tool || got == "" {
		t.Errorf("Tool = %q, want %q", got, fx.Tool)
	}

	runReads(t, reader.Summarize, fx)

	for _, plan := range slices.Concat(fx.Readable, fx.Hostile) {
		t.Run("no secret in "+plan.Name, func(t *testing.T) {
			t.Parallel()

			testNoSecret(t, reader, plan)
		})
	}
}

// RunPlanRevealer runs the suite of plansummary.PlanRevealer. Each text of
// Secrets of a readable plan must be in the answer.
func RunPlanRevealer(t *testing.T, revealer plansummary.PlanRevealer, fx PlanFixtures) {
	t.Helper()

	if got := revealer.Tool(); got != fx.Tool || got == "" {
		t.Errorf("Tool = %q, want %q", got, fx.Tool)
	}

	runReads(t, revealer.Reveal, fx)

	for _, plan := range fx.Readable {
		t.Run("the values of "+plan.Name, func(t *testing.T) {
			t.Parallel()

			summary, err := revealer.Reveal(t.Context(), bytes.NewReader(plan.Display))
			if err != nil {
				t.Fatalf("Reveal: %v", err)
			}

			for _, secret := range plan.Secrets {
				if !strings.Contains(shown(summary), secret) {
					t.Errorf("the reveal does not show the value %q", secret)
				}
			}
		})
	}
}

// read is Summarize or Reveal.
type read func(ctx context.Context, display io.Reader) (plansummary.UnitSummary, error)

// runReads runs the cases that the two ports share.
func runReads(t *testing.T, summarize read, fx PlanFixtures) {
	t.Helper()

	if len(fx.Readable) == 0 || len(fx.Hostile) == 0 || len(fx.Unreadable) == 0 {
		t.Fatal("the suite needs readable, hostile and unreadable plans")
	}

	for _, plan := range fx.Readable {
		t.Run(plan.Name, func(t *testing.T) {
			t.Parallel()

			testReadable(t, summarize, plan)
		})
	}

	for name, body := range fx.Unreadable {
		t.Run("unreadable: "+name, func(t *testing.T) {
			t.Parallel()

			summary, err := summarize(t.Context(), bytes.NewReader(body))
			if !errors.Is(err, plansummary.ErrPlanFormat) {
				t.Errorf("error = %v, want ErrPlanFormat", err)
			}

			wantEmpty(t, summary)
		})
	}

	t.Run("a part that changed", func(t *testing.T) {
		t.Parallel()

		part := io.MultiReader(bytes.NewReader(fx.Readable[0].Display), iotest.ErrReader(errPart))

		summary, err := summarize(t.Context(), part)
		if !errors.Is(err, errPart) {
			t.Errorf("error = %v, want the error of the part", err)
		}

		wantEmpty(t, summary)
	})

	t.Run("a canceled context", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		summary, err := summarize(ctx, bytes.NewReader(fx.Readable[0].Display))
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}

		wantEmpty(t, summary)
	})
}

// testReadable checks the changes, their order and the count of the unknown
// values.
func testReadable(t *testing.T, summarize read, plan PlanFixture) {
	t.Helper()

	summary, err := summarize(t.Context(), bytes.NewReader(plan.Display))
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	got := make([]string, 0, len(summary.Changes))
	unknown, quiet := 0, false

	for i := range summary.Changes {
		c := &summary.Changes[i]
		got = append(got, string(c.Kind)+" "+c.Address)
		unknown += c.UnknownValues

		if quiet && c.NeedsAttention() {
			t.Errorf("%s needs attention and comes after a change that does not", c.Address)
		}

		quiet = quiet || !c.NeedsAttention()

		checkValues(t, c)
	}

	if want := strings.Join(plan.Changes, "\n"); strings.Join(got, "\n") != want {
		t.Errorf("changes:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}

	if unknown != plan.UnknownValues {
		t.Errorf("unknown values = %d, want %d", unknown, plan.UnknownValues)
	}
}

// checkValues checks that the unknown values come first and are all counted.
func checkValues(t *testing.T, c *plansummary.ResourceChange) {
	t.Helper()

	listed, known := 0, false

	for i := range c.Values {
		v := &c.Values[i]
		open := v.Before.State() == plansummary.ValueUnknown || v.After.State() == plansummary.ValueUnknown
		if open {
			listed++
		}

		if open && known {
			t.Errorf("%s %s is unknown and comes after a known value", c.Address, v.Path)
		}

		known = known || !open
	}

	if listed > c.UnknownValues || (c.ValuesOmitted == 0 && listed != c.UnknownValues) {
		t.Errorf("%s lists %d unknown values and counts %d", c.Address, listed, c.UnknownValues)
	}
}

// testNoSecret checks that no form of the summary holds a secret, and that
// each named value is masked on each side that has a value.
func testNoSecret(t *testing.T, reader plansummary.PlanReader, plan PlanFixture) {
	t.Helper()

	summary, err := reader.Summarize(t.Context(), bytes.NewReader(plan.Display))
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}

	for _, secret := range plan.Secrets {
		if !bytes.Contains(plan.Display, []byte(secret)) {
			t.Errorf("the plan does not hold the secret %q, so the case proves nothing", secret)
		}

		if strings.Contains(shown(summary), secret) || strings.Contains(fmt.Sprintf("%#v", summary), secret) {
			t.Errorf("the summary holds the secret %q", secret)
		}
	}

	found := map[string]bool{}

	for i := range summary.Changes {
		c := &summary.Changes[i]
		for j := range c.Values {
			v := &c.Values[j]
			found[c.Address+" "+v.Path] = !visible(v.Before) && !visible(v.After)
		}
	}

	for _, value := range plan.Masked {
		if masked, listed := found[value]; !listed || !masked {
			t.Errorf("%s: listed %t, masked %t; want both", value, listed, masked)
		}
	}
}

// visible reports whether v tells something about its content.
func visible(v plansummary.PlanValue) bool {
	return v.State() == plansummary.ValueShown || v.State() == plansummary.ValueOmitted
}

// shown returns each text of a summary that a person can see.
func shown(s plansummary.UnitSummary) string {
	var b strings.Builder

	for i := range s.Changes {
		c := &s.Changes[i]
		fmt.Fprintln(&b, c.Address, c.Type, c.Kind, c.MovedFrom, c.ToolAction)

		for j := range c.Values {
			v := &c.Values[j]
			fmt.Fprintf(&b, "%s %s %s\n", v.Path, v.Before.JSON(), v.After.JSON())
		}
	}

	return b.String()
}

// wantEmpty checks that a read with an error gives no part of a summary.
func wantEmpty(t *testing.T, s plansummary.UnitSummary) {
	t.Helper()

	if len(s.Changes) != 0 || s.Outputs != nil || s.Drift != nil {
		t.Errorf("a read with an error gives a summary with %d changes", len(s.Changes))
	}
}
