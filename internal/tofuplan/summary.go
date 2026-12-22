package tofuplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const (
	// maxPlanItems bounds the variables, the outputs and the drift of one plan.
	maxPlanItems = 100_000
	// maxShownActions is the most actions of one change that ToolAction names.
	maxShownActions = 4
)

// actionWord is an action that a summary can repeat. The text comes from a
// runner, so another text is not repeated.
var actionWord = regexp.MustCompile(`^[a-z][a-z-]{0,31}$`)

// SummaryReader implements plansummary.PlanReader for OpenTofu plans.
type SummaryReader struct{}

// SummaryRevealer implements plansummary.PlanRevealer for OpenTofu plans.
type SummaryRevealer struct{}

var (
	_ plansummary.PlanReader   = SummaryReader{}
	_ plansummary.PlanRevealer = SummaryRevealer{}
)

// Tool returns the tool of the plans.
func (SummaryReader) Tool() string { return workspace.InventoryTool }

// Tool returns the tool of the plans.
func (SummaryRevealer) Tool() string { return workspace.InventoryTool }

// Summarize implements plansummary.PlanReader. It reads the text that
// `tofu show -json` writes.
func (SummaryReader) Summarize(ctx context.Context, display io.Reader) (plansummary.UnitSummary, error) {
	return summarize(ctx, display, newClassifier())
}

// Reveal implements plansummary.PlanRevealer.
func (SummaryRevealer) Reveal(ctx context.Context, display io.Reader) (plansummary.UnitSummary, error) {
	c := newClassifier()
	c.reveal = true

	return summarize(ctx, display, c)
}

// summarize reads one plan document two times: first for the sensitive values,
// then for the changes.
func summarize(ctx context.Context, display io.Reader, c *classifier) (plansummary.UnitSummary, error) {
	var none plansummary.UnitSummary

	doc, err := openPlan(display)
	if err != nil {
		return none, err
	}

	if !c.reveal {
		err = c.learnDocument(ctx, doc)
		if err != nil {
			return none, err
		}
	}

	var changes planread.Summary

	_, err = planread.Each(doc["resource_changes"], plansummary.MaxSummaryChanges, "the list of changes",
		func(raw json.RawMessage) error { return c.addChange(ctx, &changes, raw) })
	if err != nil {
		return none, err
	}

	outputs, err := countOutputs(ctx, doc["output_changes"])
	if err != nil {
		return none, err
	}

	drift, err := planread.Each(doc["resource_drift"], maxPlanItems, "the drift",
		func(json.RawMessage) error { return ctx.Err() })
	if err != nil {
		return none, err
	}

	return plansummary.UnitSummary{Changes: changes.Changes(), Outputs: &outputs, Drift: &drift}, nil
}

// openPlan reads the document and checks that it is a complete plan of a known
// format.
func openPlan(display io.Reader) (map[string]json.RawMessage, error) {
	doc, err := planread.Open(display, planread.MaxBytes)
	if err != nil {
		return nil, fmt.Errorf("read the OpenTofu plan: %w", err)
	}

	version, err := planread.Text(doc["format_version"], "the format version")
	if err != nil {
		return nil, err
	}

	if !knownPlanFormat(version) {
		return nil, fmt.Errorf("%w: its format version is not known", plansummary.ErrPlanFormat)
	}

	if !isPlan(doc) {
		return nil, fmt.Errorf("%w: it is not a plan", plansummary.ErrPlanFormat)
	}

	errored, err := planread.Flag(doc["errored"], "the error flag")
	if err != nil {
		return nil, err
	}

	if errored {
		return nil, fmt.Errorf("%w: OpenTofu ended with an error, so the plan is not complete",
			plansummary.ErrPlanFormat)
	}

	// A deferred change is not in the list of changes. OpenTofu does not write
	// one, and a summary without it would hide it.
	deferred, err := planread.Each(doc["deferred_changes"], maxPlanItems, "the list of deferred changes",
		func(json.RawMessage) error { return nil })
	if err != nil {
		return nil, err
	}

	if deferred > 0 {
		return nil, fmt.Errorf("%w: it holds deferred changes", plansummary.ErrPlanFormat)
	}

	return doc, nil
}

// isPlan reports whether doc is a plan. OpenTofu writes a state with the same
// command and the same field for the version. A state has the field values, and
// none of the fields that a plan has.
func isPlan(doc map[string]json.RawMessage) bool {
	if _, state := doc["values"]; state {
		return false
	}

	for _, name := range []string{"planned_values", "configuration", "resource_changes"} {
		if !planread.Missing(doc[name]) {
			return true
		}
	}

	return false
}

// rawChange is one change of a plan with its two sides decoded.
type rawChange struct {
	fields, change          map[string]json.RawMessage
	before, after           any
	beforeMarks, afterMarks any
}

// readChange decodes one resource change or output change.
func readChange(fields, change map[string]json.RawMessage) (rawChange, error) {
	out := rawChange{
		fields: fields, change: change, before: nil, after: nil, beforeMarks: nil, afterMarks: nil,
	}

	for _, part := range []struct {
		key  string
		into *any
	}{
		{"before", &out.before},
		{"after", &out.after},
		{"before_sensitive", &out.beforeMarks},
		{"after_sensitive", &out.afterMarks},
	} {
		value, err := planread.Value(change[part.key], "one side of a change")
		if err != nil {
			return out, err
		}

		*part.into = value
	}

	return out, nil
}

// readResource decodes one item of the list of changes.
func readResource(ctx context.Context, raw json.RawMessage) (rawChange, error) {
	var none rawChange

	if err := ctx.Err(); err != nil {
		return none, fmt.Errorf("read the changes of the plan: %w", err)
	}

	fields, err := planread.Fields(raw, "a resource change")
	if err != nil {
		return none, err
	}

	change, err := planread.Fields(fields["change"], "the change of a resource")
	if err != nil {
		return none, err
	}

	out, err := readChange(fields, change)
	if err != nil {
		return none, err
	}

	resourceType, err := planread.Text(fields["type"], "the type of a resource")
	if err != nil {
		return none, err
	}

	out.beforeMarks = dataMarks(resourceType, out.before, out.beforeMarks)
	out.afterMarks = dataMarks(resourceType, out.after, out.afterMarks)

	return out, nil
}

// learnDocument records each value that the plan marks as sensitive, in each
// part of the plan that has marks.
func (c *classifier) learnDocument(ctx context.Context, doc map[string]json.RawMessage) error {
	for _, part := range []string{"resource_changes", "resource_drift"} {
		_, err := planread.Each(doc[part], plansummary.MaxSummaryChanges, "the list of changes",
			func(raw json.RawMessage) error {
				change, err := readResource(ctx, raw)
				if err != nil {
					return err
				}

				return c.learnSides(&change)
			})
		if err != nil {
			return fmt.Errorf("read the sensitive values: %w", err)
		}
	}

	err := planread.EachField(doc["output_changes"], maxPlanItems, "the output changes",
		func(_ string, raw json.RawMessage) error {
			fields, err := planread.Fields(raw, "an output change")
			if err != nil {
				return err
			}

			change, err := readChange(nil, fields)
			if err != nil {
				return err
			}

			return errors.Join(ctx.Err(), c.learnSides(&change))
		})
	if err != nil {
		return fmt.Errorf("read the sensitive outputs: %w", err)
	}

	prior, err := planread.Fields(doc["prior_state"], "the state before the plan")
	if err != nil {
		return err
	}

	for _, state := range []json.RawMessage{prior["values"], doc["planned_values"]} {
		if err := c.learnState(ctx, state); err != nil {
			return err
		}
	}

	return c.learnVariables(doc)
}

// learnSides records the sensitive values of the two sides of a change.
func (c *classifier) learnSides(change *rawChange) error {
	return errors.Join(
		c.learnPlan(change.before, change.beforeMarks), c.learnPlan(change.after, change.afterMarks),
	)
}

// learnState records the sensitive values of a state: its outputs and the
// resources of its modules.
func (c *classifier) learnState(ctx context.Context, raw json.RawMessage) error {
	state, err := planread.Fields(raw, "a state")
	if err != nil {
		return err
	}

	err = planread.EachField(state["outputs"], maxPlanItems, "the outputs of a state",
		func(_ string, raw json.RawMessage) error { return c.learnMarked(raw, "value", "sensitive") })
	if err != nil {
		return fmt.Errorf("read the outputs of a state: %w", err)
	}

	return c.learnModule(ctx, state["root_module"])
}

// learnModule records the sensitive values of one module and of the modules in
// it. The limit of planread.Open on the nesting bounds the calls.
func (c *classifier) learnModule(ctx context.Context, raw json.RawMessage) error {
	module, err := planread.Fields(raw, "a module")
	if err != nil {
		return err
	}

	_, err = planread.Each(module["resources"], maxPlanItems, "the resources of a module",
		func(raw json.RawMessage) error {
			return errors.Join(ctx.Err(), c.learnMarked(raw, "values", "sensitive_values"))
		})
	if err != nil {
		return fmt.Errorf("read the resources of a module: %w", err)
	}

	_, err = planread.Each(module["child_modules"], maxPlanItems, "the modules of a module",
		func(raw json.RawMessage) error { return c.learnModule(ctx, raw) })
	if err != nil {
		return fmt.Errorf("read the modules of a module: %w", err)
	}

	return nil
}

// learnMarked records the sensitive parts of the field valueKey of the object
// raw. Its field markKey holds the marks.
func (c *classifier) learnMarked(raw json.RawMessage, valueKey, markKey string) error {
	fields, err := planread.Fields(raw, "a part of a state")
	if err != nil {
		return err
	}

	value, err := planread.Value(fields[valueKey], "a value of a state")
	if err != nil {
		return err
	}

	marks, err := planread.Value(fields[markKey], "the marks of a state")
	if err != nil {
		return err
	}

	return c.learnPlan(value, marks)
}

// learnVariables records the value of each variable that the configuration
// marks as sensitive.
func (c *classifier) learnVariables(doc map[string]json.RawMessage) error {
	configuration, err := planread.Fields(doc["configuration"], "the configuration")
	if err != nil {
		return err
	}

	root, err := planread.Fields(configuration["root_module"], "the root module")
	if err != nil {
		return err
	}

	sensitive := map[string]bool{}

	err = planread.EachField(root["variables"], maxPlanItems, "the variables of the configuration",
		func(name string, raw json.RawMessage) error {
			variable, readErr := planread.Fields(raw, "a variable of the configuration")
			if readErr != nil {
				return readErr
			}

			sensitive[name], readErr = planread.Flag(variable["sensitive"], "the mark of a variable")

			return readErr
		})
	if err != nil {
		return fmt.Errorf("read the variables: %w", err)
	}

	err = planread.EachField(doc["variables"], maxPlanItems, "the variables",
		func(name string, raw json.RawMessage) error {
			if !sensitive[name] {
				return nil
			}

			given, readErr := planread.Fields(raw, "a variable")
			if readErr != nil {
				return readErr
			}

			value, readErr := planread.Value(given["value"], "the value of a variable")
			if readErr != nil {
				return readErr
			}

			return c.learnPlan(value, true)
		})
	if err != nil {
		return fmt.Errorf("read the values of the variables: %w", err)
	}

	return nil
}

// addChange adds one resource change to the summary. It leaves out a resource
// with no change.
func (c *classifier) addChange(ctx context.Context, changes *planread.Summary, raw json.RawMessage) error {
	resource, err := readResource(ctx, raw)
	if err != nil {
		return err
	}

	out, err := describe(resource)
	if err != nil {
		return err
	}

	unknown, err := planread.Value(resource.change["after_unknown"], "the unknown values of a change")
	if err != nil {
		return err
	}

	if out.Kind == "" {
		if !holdsTrue(unknown) && planread.DigestOf(resource.before) == planread.DigestOf(resource.after) {
			return nil
		}

		// The plan says that nothing changes, and its values say that something
		// does.
		out.Kind, out.ToolAction = plansummary.ChangeUnknown, actionNoOp
	}

	if !c.reveal {
		c.learnChange(&resource)
	}

	values := planread.Compare(
		c.node(0, resource.before, resource.beforeMarks, nil),
		c.node(0, resource.after, resource.afterMarks, unknown),
	)

	if err = changes.Add(out, values); err != nil {
		return fmt.Errorf("add a change to the summary: %w", err)
	}

	return nil
}

// describe returns the change without its values. The kind is empty for a
// resource with no change.
func describe(resource rawChange) (plansummary.ResourceChange, error) {
	var out plansummary.ResourceChange

	for _, part := range []struct {
		key  string
		into *string
	}{
		{"address", &out.Address},
		{"deposed", &out.Deposed},
		{"type", &out.Type},
		{"previous_address", &out.MovedFrom},
	} {
		text, err := planread.Text(resource.fields[part.key], "a name of a resource")
		if err != nil {
			return out, err
		}

		*part.into = text
	}

	actions, err := readActions(resource.change["actions"])
	if err != nil {
		return out, err
	}

	out.Importing = !planread.Missing(resource.change["importing"])
	setKind(&out, actions)

	return out, nil
}

// readActions returns the actions of a change. Each change has one or more.
func readActions(raw json.RawMessage) ([]string, error) {
	var actions []string

	count, err := planread.Each(raw, maxPlanItems, "the list of actions", func(item json.RawMessage) error {
		action, err := planread.Text(item, "an action")
		if err != nil {
			return err
		}

		if len(actions) <= maxShownActions {
			actions = append(actions, action)
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the actions of a change: %w", err)
	}

	if count == 0 {
		return nil, fmt.Errorf("%w: a change has no action", plansummary.ErrPlanFormat)
	}

	return actions, nil
}

// kindRule is the kind of one action list. moved is the kind when the
// resource has a previous address, and imported the kind when the change
// imports the resource. A change that imports is an import first.
type kindRule struct {
	plain, moved, imported plansummary.ChangeKind
	order                  plansummary.ReplaceOrder
}

// ruleOf returns the rule of an action list, with its actions joined by a
// comma. An empty kind is a resource with no change. It returns false for an
// action list that no kind covers.
func ruleOf(actions string) (kindRule, bool) {
	switch actions {
	case actionCreate:
		return kindRule{
			plain:    plansummary.ChangeCreate,
			moved:    plansummary.ChangeCreate,
			imported: plansummary.ChangeImport,
			order:    "",
		}, true
	case actionUpdate:
		return kindRule{
			plain:    plansummary.ChangeUpdate,
			moved:    plansummary.ChangeMove,
			imported: plansummary.ChangeImport,
			order:    "",
		}, true
	case actionRead:
		return kindRule{
			plain:    plansummary.ChangeRead,
			moved:    plansummary.ChangeRead,
			imported: plansummary.ChangeImport,
			order:    "",
		}, true
	case actionNoOp:
		return kindRule{plain: "", moved: plansummary.ChangeMove, imported: plansummary.ChangeImport, order: ""}, true
	case actionDelete:
		return kindRule{
			plain:    plansummary.ChangeDelete,
			moved:    plansummary.ChangeDelete,
			imported: plansummary.ChangeDelete,
			order:    "",
		}, true
	case actionForget:
		return kindRule{
			plain:    plansummary.ChangeForget,
			moved:    plansummary.ChangeForget,
			imported: plansummary.ChangeForget,
			order:    "",
		}, true
	case actionCreate + "," + actionDelete:
		return kindRule{
			plain:    plansummary.ChangeReplace,
			moved:    plansummary.ChangeReplace,
			imported: plansummary.ChangeReplace,
			order:    plansummary.ReplaceCreateFirst,
		}, true
	case actionDelete + "," + actionCreate:
		return kindRule{
			plain:    plansummary.ChangeReplace,
			moved:    plansummary.ChangeReplace,
			imported: plansummary.ChangeReplace,
			order:    plansummary.ReplaceDeleteFirst,
		}, true
	default:
		return kindRule{plain: "", moved: "", imported: "", order: ""}, false
	}
}

// setKind sets the kind of c, or leaves it empty for a resource with no
// change. An action that has no rule is ChangeUnknown, and never "no change".
func setKind(c *plansummary.ResourceChange, actions []string) {
	text := actionText(actions)
	rule, ok := ruleOf(text)

	switch {
	case !ok:
		c.Kind, c.ToolAction = plansummary.ChangeUnknown, text
	case c.Importing:
		c.Kind, c.Order = rule.imported, rule.order
	case c.MovedFrom != "":
		c.Kind, c.Order = rule.moved, rule.order
	default:
		c.Kind, c.Order = rule.plain, rule.order
	}
}

// actionText returns the actions as one text, or empty when one of them is not
// a plain word.
func actionText(actions []string) string {
	if len(actions) > maxShownActions {
		return ""
	}

	for _, action := range actions {
		if !actionWord.MatchString(action) {
			return ""
		}
	}

	return strings.Join(actions, ",")
}

// countOutputs counts the outputs that change. An output that differs counts,
// also when its action says that nothing changes.
func countOutputs(ctx context.Context, raw json.RawMessage) (int, error) {
	count := 0

	err := planread.EachField(raw, maxPlanItems, "the output changes", func(_ string, raw json.RawMessage) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("read the outputs of the plan: %w", err)
		}

		fields, err := planread.Fields(raw, "an output change")
		if err != nil {
			return err
		}

		actions, err := readActions(fields["actions"])
		if err != nil {
			return err
		}

		change, err := readChange(nil, fields)
		if err != nil {
			return err
		}

		unknown, err := planread.Value(fields["after_unknown"], "the unknown values of an output")
		if err != nil {
			return err
		}

		if !slices.Equal(actions, []string{actionNoOp}) || holdsTrue(unknown) ||
			planread.DigestOf(change.before) != planread.DigestOf(change.after) {
			count++
		}

		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("count the outputs of the plan: %w", err)
	}

	return count, nil
}
