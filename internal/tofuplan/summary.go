package tofuplan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/pkg/changeorder"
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

// SummaryReader implements changeorder.PlanReader for OpenTofu plans.
type SummaryReader struct{}

// SummaryRevealer implements changeorder.PlanRevealer for OpenTofu plans.
type SummaryRevealer struct{}

var (
	_ changeorder.PlanReader   = SummaryReader{}
	_ changeorder.PlanRevealer = SummaryRevealer{}
)

// Tool returns the tool of the plans.
func (SummaryReader) Tool() string { return workspace.InventoryTool }

// Tool returns the tool of the plans.
func (SummaryRevealer) Tool() string { return workspace.InventoryTool }

// Summarize implements changeorder.PlanReader. It reads the text that
// `tofu show -json` writes.
func (SummaryReader) Summarize(ctx context.Context, display io.Reader) (changeorder.UnitSummary, error) {
	return summarize(ctx, display, &classifier{reveal: false, secrets: map[string]struct{}{}})
}

// Reveal implements changeorder.PlanRevealer.
func (SummaryRevealer) Reveal(ctx context.Context, display io.Reader) (changeorder.UnitSummary, error) {
	return summarize(ctx, display, &classifier{reveal: true, secrets: map[string]struct{}{}})
}

// summarize reads one plan document two times: first for the sensitive values,
// then for the changes.
func summarize(ctx context.Context, display io.Reader, c *classifier) (changeorder.UnitSummary, error) {
	var none changeorder.UnitSummary

	doc, err := openPlan(display)
	if err != nil {
		return none, err
	}

	if !c.reveal {
		err = c.learnPlan(ctx, doc)
		if err != nil {
			return none, err
		}
	}

	var changes planread.Summary

	_, err = planread.Each(doc["resource_changes"], changeorder.MaxSummaryChanges, "the list of changes",
		func(raw json.RawMessage) error { return c.addChange(ctx, &changes, raw) })
	if err != nil {
		return none, err
	}

	outputs, err := countOutputs(doc["output_changes"])
	if err != nil {
		return none, err
	}

	drift, err := planread.Each(doc["resource_drift"], maxPlanItems, "the drift",
		func(json.RawMessage) error { return nil })
	if err != nil {
		return none, err
	}

	return changeorder.UnitSummary{Changes: changes.Changes(), Outputs: outputs, Drift: drift}, nil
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
		return nil, fmt.Errorf("%w: its format version is not known", changeorder.ErrPlanFormat)
	}

	errored, err := planread.Flag(doc["errored"], "the error flag")
	if err != nil {
		return nil, err
	}

	if errored {
		return nil, fmt.Errorf("%w: OpenTofu ended with an error, so the plan is not complete",
			changeorder.ErrPlanFormat)
	}

	// A deferred change is not in the list of changes. OpenTofu does not write
	// one, and a summary without it would hide it.
	deferred, err := planread.Each(doc["deferred_changes"], maxPlanItems, "the list of deferred changes",
		func(json.RawMessage) error { return nil })
	if err != nil {
		return nil, err
	}

	if deferred > 0 {
		return nil, fmt.Errorf("%w: it holds deferred changes", changeorder.ErrPlanFormat)
	}

	return doc, nil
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

	return readChange(fields, change)
}

// learnPlan records each value that the plan marks as sensitive: in the
// changes of the resources, in the changes of the outputs and in the
// variables.
func (c *classifier) learnPlan(ctx context.Context, doc map[string]json.RawMessage) error {
	_, err := planread.Each(doc["resource_changes"], changeorder.MaxSummaryChanges, "the list of changes",
		func(raw json.RawMessage) error {
			change, err := readResource(ctx, raw)
			if err != nil {
				return err
			}

			c.learn(change.before, change.beforeMarks)
			c.learn(change.after, change.afterMarks)

			return nil
		})
	if err != nil {
		return fmt.Errorf("read the sensitive values: %w", err)
	}

	outputs, err := planread.Fields(doc["output_changes"], "the output changes")
	if err != nil {
		return err
	}

	for _, raw := range outputs {
		fields, err := planread.Fields(raw, "an output change")
		if err != nil {
			return err
		}

		change, err := readChange(nil, fields)
		if err != nil {
			return err
		}

		c.learn(change.before, change.beforeMarks)
		c.learn(change.after, change.afterMarks)
	}

	return c.learnVariables(doc)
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

	declared, err := planread.Fields(root["variables"], "the variables of the configuration")
	if err != nil {
		return err
	}

	values, err := planread.Fields(doc["variables"], "the variables")
	if err != nil {
		return err
	}

	for name, raw := range declared {
		variable, err := planread.Fields(raw, "a variable of the configuration")
		if err != nil {
			return err
		}

		sensitive, err := planread.Flag(variable["sensitive"], "the mark of a variable")
		if err != nil {
			return err
		}

		if !sensitive {
			continue
		}

		given, err := planread.Fields(values[name], "a variable")
		if err != nil {
			return err
		}

		value, err := planread.Value(given["value"], "the value of a variable")
		if err != nil {
			return err
		}

		c.learnAll(value)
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

	out, listed, err := describe(resource)
	if err != nil || !listed {
		return err
	}

	unknown, err := planread.Value(resource.change["after_unknown"], "the unknown values of a change")
	if err != nil {
		return err
	}

	values := planread.Compare(
		c.node(resource.before, resource.beforeMarks, nil),
		c.node(resource.after, resource.afterMarks, unknown),
	)

	if err = changes.Add(out, values); err != nil {
		return fmt.Errorf("add a change to the summary: %w", err)
	}

	return nil
}

// describe returns the change without its values. It returns false for a
// resource with no change.
func describe(resource rawChange) (changeorder.ResourceChange, bool, error) {
	var out changeorder.ResourceChange

	for _, part := range []struct {
		key  string
		into *string
	}{
		{"address", &out.Address},
		{"type", &out.Type},
		{"previous_address", &out.MovedFrom},
	} {
		text, err := planread.Text(resource.fields[part.key], "a name of a resource")
		if err != nil {
			return out, false, err
		}

		*part.into = text
	}

	actions, err := readActions(resource.change["actions"])
	if err != nil {
		return out, false, err
	}

	out.Importing = !planread.Missing(resource.change["importing"])
	setKind(&out, actions)

	return out, out.Kind != "", nil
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
		return nil, fmt.Errorf("%w: a change has no action", changeorder.ErrPlanFormat)
	}

	return actions, nil
}

// kindRule is the kind of one action list. moved is the kind when the
// resource has a previous address, and imported the kind when the change
// imports the resource. A change that imports is an import first.
type kindRule struct {
	plain, moved, imported changeorder.ChangeKind
	order                  changeorder.ReplaceOrder
}

// ruleOf returns the rule of an action list, with its actions joined by a
// comma. An empty kind is a resource with no change. It returns false for an
// action list that no kind covers.
func ruleOf(actions string) (kindRule, bool) {
	switch actions {
	case actionCreate:
		return kindRule{
			plain:    changeorder.ChangeCreate,
			moved:    changeorder.ChangeCreate,
			imported: changeorder.ChangeImport,
			order:    "",
		}, true
	case actionUpdate:
		return kindRule{
			plain:    changeorder.ChangeUpdate,
			moved:    changeorder.ChangeMove,
			imported: changeorder.ChangeImport,
			order:    "",
		}, true
	case actionRead:
		return kindRule{
			plain:    changeorder.ChangeRead,
			moved:    changeorder.ChangeRead,
			imported: changeorder.ChangeImport,
			order:    "",
		}, true
	case actionNoOp:
		return kindRule{plain: "", moved: changeorder.ChangeMove, imported: changeorder.ChangeImport, order: ""}, true
	case actionDelete:
		return kindRule{
			plain:    changeorder.ChangeDelete,
			moved:    changeorder.ChangeDelete,
			imported: changeorder.ChangeDelete,
			order:    "",
		}, true
	case actionForget:
		return kindRule{
			plain:    changeorder.ChangeForget,
			moved:    changeorder.ChangeForget,
			imported: changeorder.ChangeForget,
			order:    "",
		}, true
	case actionCreate + "," + actionDelete:
		return kindRule{
			plain:    changeorder.ChangeReplace,
			moved:    changeorder.ChangeReplace,
			imported: changeorder.ChangeReplace,
			order:    changeorder.ReplaceCreateFirst,
		}, true
	case actionDelete + "," + actionCreate:
		return kindRule{
			plain:    changeorder.ChangeReplace,
			moved:    changeorder.ChangeReplace,
			imported: changeorder.ChangeReplace,
			order:    changeorder.ReplaceDeleteFirst,
		}, true
	default:
		return kindRule{plain: "", moved: "", imported: "", order: ""}, false
	}
}

// setKind sets the kind of c, or leaves it empty for a resource with no
// change. An action that has no rule is ChangeUnknown, and never "no change".
func setKind(c *changeorder.ResourceChange, actions []string) {
	rule, ok := ruleOf(strings.Join(actions, ","))

	switch {
	case !ok:
		c.Kind, c.ToolAction = changeorder.ChangeUnknown, actionText(actions)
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

// countOutputs counts the outputs that change.
func countOutputs(raw json.RawMessage) (int, error) {
	outputs, err := planread.Fields(raw, "the output changes")
	if err != nil {
		return 0, err
	}

	count := 0

	for _, output := range outputs {
		change, err := planread.Fields(output, "an output change")
		if err != nil {
			return 0, err
		}

		actions, err := readActions(change["actions"])
		if err != nil {
			return 0, err
		}

		if !slices.Equal(actions, []string{actionNoOp}) {
			count++
		}
	}

	return count, nil
}
