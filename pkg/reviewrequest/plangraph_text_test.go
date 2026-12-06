package reviewrequest_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/reviewrequest"
)

// TestNewPlanGraphRefusesHostileText sends the same hostile text to each place
// where NewPlanGraph reads text: an operation, a read, an edge and an
// unresolved token. Each guard of the grammar has a row that fails when the
// guard is removed.
func TestNewPlanGraphRefusesHostileText(t *testing.T) {
	t.Parallel()

	texts := map[string]string{
		"513 bytes":      "aws_instance." + strings.Repeat("a", 513-len("aws_instance.")),
		"256 KiB":        "aws_instance." + strings.Repeat("a", 256<<10),
		"hidden":         "aws_instance.a\u202eb",
		"invalid UTF-8":  "aws_instance.\xff",
		"two dots":       "aws_instance..a",
		"a space":        "aws_instance.a b",
		"a newline":      "aws_instance.a\nb",
		"an empty text":  "",
		"a path escape":  "aws_instance.a/../b",
		"a quote escape": `aws_instance.a["b\"]`,
		// Only the checks of the whole text refuse these four: the scan of a
		// quoted key reads any byte that is not a control byte.
		"a hidden character in a quoted key": "aws_instance.a[\"\u200b\"]",
		"two dots in a quoted key":           `aws_instance.a["a..b"]`,
		"a hidden character in a module key": "module.m[\"\u200b\"].aws_instance.a",
		"two dots in a module key":           `module.m["a..b"].aws_instance.a`,
	}

	places := map[string]func(text string) (reviewrequest.PlanGraph, error){
		"an operation": func(text string) (reviewrequest.PlanGraph, error) {
			return reviewrequest.NewPlanGraph(
				[]reviewrequest.Operation{testOperation(text, reviewrequest.OperationUpdate)}, nil, nil, nil,
			)
		},
		"a read": func(text string) (reviewrequest.PlanGraph, error) {
			return reviewrequest.NewPlanGraph(
				[]reviewrequest.Operation{testOperation("aws_instance.web", reviewrequest.OperationUpdate)},
				[]string{text}, nil, nil,
			)
		},
		"the source of an edge": func(text string) (reviewrequest.PlanGraph, error) {
			return reviewrequest.NewPlanGraph(
				[]reviewrequest.Operation{testOperation("aws_instance.web", reviewrequest.OperationUpdate)},
				nil, []reviewrequest.Edge{{From: text, To: "aws_instance.web"}}, nil,
			)
		},
		"the target of an edge": func(text string) (reviewrequest.PlanGraph, error) {
			return reviewrequest.NewPlanGraph(
				[]reviewrequest.Operation{testOperation("aws_instance.web", reviewrequest.OperationUpdate)},
				nil, []reviewrequest.Edge{{From: "aws_instance.web", To: text}}, nil,
			)
		},
	}

	for placeName, build := range places {
		for textName, text := range texts {
			t.Run(placeName+" with "+textName, func(t *testing.T) {
				t.Parallel()

				if _, err := build(text); !errors.Is(err, reviewrequest.ErrPlanAddress) {
					t.Fatalf("NewPlanGraph() error = %v, want ErrPlanAddress", err)
				}
			})
		}
	}
}

// TestNewPlanGraphRefusesHostileToken sends hostile text to the unresolved
// tokens, which use the reference grammar.
func TestNewPlanGraphRefusesHostileToken(t *testing.T) {
	t.Parallel()

	tokens := map[string]string{
		"513 bytes":     strings.Repeat("a", 513),
		"256 KiB":       strings.Repeat("a", 256<<10),
		"hidden":        "module.a\u202eb",
		"invalid UTF-8": "module.\xff",
		"two dots":      "module..a",
		"a space":       "module.a b",
	}

	for name, token := range tokens {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := reviewrequest.NewPlanGraph(
				[]reviewrequest.Operation{testOperation("aws_instance.web", reviewrequest.OperationUpdate)},
				nil, nil, []string{token},
			)
			if !errors.Is(err, reviewrequest.ErrPlanAddress) {
				t.Fatalf("NewPlanGraph() error = %v, want ErrPlanAddress", err)
			}
		})
	}
}

// TestExportedGrammarMatchesTheGraph proves that the exported checks give the
// same answer as the graph for a valid and an invalid text of each kind.
func TestExportedGrammarMatchesTheGraph(t *testing.T) {
	t.Parallel()

	if !reviewrequest.IsPlanAddress("module.a.aws_instance.b[0]") {
		t.Error("IsPlanAddress() = false, want true for a module resource")
	}

	if reviewrequest.IsPlanAddress("module.a") {
		t.Error("IsPlanAddress() = true, want false for a module address")
	}

	for _, module := range []string{"module.a", `module.a["x"].module.b`} {
		if !reviewrequest.IsPlanModuleAddress(module) {
			t.Errorf("IsPlanModuleAddress(%q) = false, want true", module)
		}
	}

	for _, module := range []string{
		"", "module.", "module.a.", "aws_instance.a", "module..a", "module.a\u202eb",
		"module." + strings.Repeat("a", 513),
		"module.m[\"\u200b\"]", `module.m["a..b"]`,
	} {
		if reviewrequest.IsPlanModuleAddress(module) {
			t.Errorf("IsPlanModuleAddress(%.20q) = true, want false", module)
		}
	}

	// A quoted key may hold a letter such as U+3164, which only looks blank:
	// the grammar reads the key as data, and the check for hidden characters
	// refuses control, format and separator characters only.
	if !reviewrequest.IsPlanAddress("aws_instance.a[\"\u3164\"]") {
		t.Error("IsPlanAddress() = false, want true for a quoted key with U+3164")
	}

	if reviewrequest.IsPlanAddress("aws_instance.a[\"\u200b\"]") ||
		reviewrequest.IsPlanAddress("aws_instance.a[\"\u202e\"]") {
		t.Error("IsPlanAddress() = true, want false for a quoted key with a hidden character")
	}

	if !reviewrequest.IsPlanReference("var.a") || reviewrequest.IsPlanReference("var..a") {
		t.Error("IsPlanReference() does not follow the grammar")
	}
}
