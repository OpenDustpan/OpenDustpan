package profile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// TestGrantsPhase is the table of the access of a secret and the phase of a job.
// A phase or an access that this version does not know gets nothing.
func TestGrantsPhase(t *testing.T) {
	t.Parallel()

	for access, want := range map[string]map[job.PhaseKind]bool{
		"":          {job.PhasePlan: true, job.PhaseApply: true},
		AccessRead:  {job.PhasePlan: true},
		AccessWrite: {job.PhaseApply: true},
		"READ":      {},
	} {
		for _, phase := range []job.PhaseKind{job.PhasePlan, job.PhaseApply, job.PhaseDeliver, "", "Plan"} {
			e := Entry{
				Path: "k", ID: "", Access: access, AllowUntrustedPreviews: true, AllowReviewUnitApplies: true,
				Secret: true, Final: false, NeverStore: false, Description: "", Kind: "", Value: nil,
			}

			if got := grantsPhase(&e, phase); got != want[phase] {
				t.Errorf("a job in the phase %q gets a secret with the access %q = %v, want %v",
					phase, access, got, want[phase])
			}
		}
	}
}

// TestEvaluatorDropsASecretOfAnotherAccess gives the evaluator the text of a
// write secret for a plan, as a reader of secrets with a defect would.
func TestEvaluatorDropsASecretOfAnotherAccess(t *testing.T) {
	t.Parallel()

	e, root := workEval(t, nil, "values: {w: {$sealed: YQ==, $access: write}}\n")
	e.secrets = func(context.Context, *jobRevision) (map[string]string, error) {
		return map[string]string{"w": "s3cret-value"}, nil
	}

	trees, err := e.computeInTime(t.Context(), []fixedProfile{root})
	if err != nil {
		t.Fatal(err)
	}

	leaf := trees.values.kid("w").only()
	if leaf == nil || !leaf.unknown || leaf.value != "" {
		t.Fatal("the plan got the text of a write secret")
	}

	for _, s := range leaf.marks.secrets {
		if s.text != "" {
			t.Fatal("the mark holds the text of a write secret")
		}
	}
}

// TestWithholdReadsTheExportsOfTheTool proves that a stack leaves out no variable of
// OpenTofu: it gets none, and no check looked at their names.
func TestWithholdReadsTheExportsOfTheTool(t *testing.T) {
	t.Parallel()

	_, root := workEval(t, nil, "values: {a: 1}\n")

	for tool, want := range map[string]int{string(launcher.ToolOpenTofu): 1, string(launcher.ToolPulumi): 0} {
		exports := newJobNode()
		unknown := &jobLeaf{value: "", marks: noJobMarks(), final: false, unknown: true, from: root}

		if err := exports.put([]string{exportOpenTofu, "a,exports.files.z\n"}, unknown); err != nil {
			t.Fatal(err)
		}

		if got := withhold(exports, tool); len(got) != want {
			t.Errorf("withhold for %s = %q, want %d names", tool, got, want)
		}
	}
}

// TestExportsRefuseAnAccessWithItsText proves the check at the open alone, where a mark
// can hold the text of the secret. A stack gets no variable of OpenTofu.
func TestExportsRefuseAnAccessWithItsText(t *testing.T) {
	t.Parallel()

	for _, access := range []string{"", AccessRead, AccessWrite} {
		for _, text := range []string{"", "s3cret-value"} {
			leaf := exportLeaf(text)
			leaf.unknown = text == ""
			leaf.marks.put(&jobSecret{
				path: "k", from: leaf.from, access: access, text: text, derived: false, exact: false,
			})

			exports := exportTree(t, map[string]*jobLeaf{"opentofu/token": leaf})

			err := checkJobExports(exports, string(launcher.ToolOpenTofu))
			if errors.Is(err, ErrInvalid) != (access != "") || strings.Contains(fmt.Sprint(err), "s3cret") {
				t.Errorf("a variable with the access %q and the text %q = %v", access, text, err)
			}

			if err := checkJobExports(exports, string(launcher.ToolPulumi)); err != nil {
				t.Errorf("a stack with the access %q = %v, want nil", access, err)
			}
		}
	}
}

// A null that removes the last leaf removes the variable too, both at
// job start and when the launcher asks for its values.
func TestDeliverSkipsAnEmptiedVariable(t *testing.T) {
	t.Parallel()

	e, _ := workEval(t, nil, "values: {a: 1}\n")
	root := exportTree(t, map[string]*jobLeaf{
		"opentofu/db/password": exportLeaf("old"),
		"opentofu/bad name":    exportLeaf(nil),
		"opentofu/region":      exportLeaf("eu"),
	})
	if err := root.put([]string{exportOpenTofu, "db", "password"}, exportLeaf(nil)); err != nil {
		t.Fatal(err)
	}
	if err := checkJobExports(root, string(launcher.ToolOpenTofu)); err != nil {
		t.Fatal(err)
	}
	got, err := e.deliver(t.Context(), root, string(launcher.ToolOpenTofu))
	if err != nil || string(got.Values) != `{"region":"eu"}` {
		t.Fatalf("values = %s, %v, want only region", got.Values, err)
	}
}

// TestDeliverRefusesAnUnknownValue proves that no unknown value becomes an empty
// file or an empty variable, without withhold.
func TestDeliverRefusesAnUnknownValue(t *testing.T) {
	t.Parallel()

	e, root := workEval(t, nil, "values: {a: 1}\n")
	leaf := func(value string, unknown bool) *jobLeaf {
		return &jobLeaf{value: value, marks: noJobMarks(), final: false, unknown: unknown, from: root}
	}

	variables := newJobNode()
	if err := variables.put([]string{exportVariables, "TOKEN"}, leaf("", true)); err != nil {
		t.Fatal(err)
	}

	if got, _, err := variablesOf(variables); err == nil {
		t.Errorf("variablesOf = %v, want an error", got)
	}

	tofu := newJobNode()
	for path, l := range map[string]*jobLeaf{"user": leaf("app", false), "password": leaf("", true)} {
		if err := tofu.put([]string{exportOpenTofu, "nested", path}, l); err != nil {
			t.Fatal(err)
		}
	}

	masks := jobMasks{eval: e, forms: nil, seen: map[string]bool{}, added: map[*jobSecret]bool{}, size: 0}
	if got, err := openTofuValues(t.Context(), tofu, &masks); err == nil {
		t.Errorf("openTofuValues = %s, want an error and no part of the value", got)
	}

	for _, part := range []string{fileKeyContent, fileKeyVariable} {
		files := newJobNode()

		for _, key := range []string{fileKeyContent, fileKeyVariable} {
			if err := files.put([]string{exportFiles, "db", key}, leaf("KUBECONFIG", key == part)); err != nil {
				t.Fatal(err)
			}
		}

		masks := jobMasks{eval: e, forms: nil, seen: map[string]bool{}, added: map[*jobSecret]bool{}, size: 0}
		if got, _, err := filesOf(t.Context(), files, &masks); err == nil {
			t.Errorf("filesOf with an unknown %s = %v, want an error", part, got)
		}
	}
}
