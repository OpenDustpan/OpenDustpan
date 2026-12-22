// Package pulumiplan reads the plan-display part of a Pulumi job as a plan
// summary. The part is the document that
// `pulumi preview --json --show-sames --show-replacement-steps` writes. Without
// --show-sames, the document leaves out a resource that only gets a new name.
// Without --show-replacement-steps, it leaves out the delete of an old copy
// that an interrupted replacement left behind, and no count in the document
// tells that it is missing.
package pulumiplan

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
	"opendustpan.org/opendustpan/pkg/stack"
)

// maxDiagnostics is the most diagnostics of one preview.
const maxDiagnostics = 100_000

// maxOperations is the most operations that the count of the changes names.
const maxOperations = 100

// severityError is the severity of a diagnostic that stopped the preview.
const severityError = "error"

// The operations of a step.
const (
	opSame                 = "same"
	opCreate               = "create"
	opUpdate               = "update"
	opDelete               = "delete"
	opRead                 = "read"
	opReplace              = "replace"
	opCreateReplacement    = "create-replacement"
	opReadReplacement      = "read-replacement"
	opImportReplacement    = "import-replacement"
	opDeleteReplaced       = "delete-replaced"
	opDiscardReplaced      = "discard-replaced"
	opRemovePendingReplace = "remove-pending-replace"
	opImport               = "import"
	opDiscard              = "discard"
	opRefresh              = "refresh"
)

// opWord is an operation that a summary can repeat. The text comes from a
// runner, so another text is not repeated.
var opWord = regexp.MustCompile(`^[a-z][a-z-]{0,31}$`)

// urnText is the start of each URN.
var urnText = regexp.MustCompile(`^urn:pulumi:`)

// SummaryReader implements changeorder.PlanReader for Pulumi previews.
type SummaryReader struct{}

// SummaryRevealer implements changeorder.PlanRevealer for Pulumi previews. A
// preview does not hold the values of its secrets, so they stay masked with
// the reason changeorder.MaskNotStored.
type SummaryRevealer struct{}

var (
	_ changeorder.PlanReader   = SummaryReader{}
	_ changeorder.PlanRevealer = SummaryRevealer{}
)

// Tool returns the tool of the plans.
func (SummaryReader) Tool() string { return stack.InventoryTool }

// Tool returns the tool of the plans.
func (SummaryRevealer) Tool() string { return stack.InventoryTool }

// Summarize implements changeorder.PlanReader.
func (SummaryReader) Summarize(ctx context.Context, display io.Reader) (changeorder.UnitSummary, error) {
	return summarize(ctx, display, classifier{reveal: false})
}

// Reveal implements changeorder.PlanRevealer.
func (SummaryRevealer) Reveal(ctx context.Context, display io.Reader) (changeorder.UnitSummary, error) {
	return summarize(ctx, display, classifier{reveal: true})
}

// summarize reads one preview document.
func summarize(ctx context.Context, display io.Reader, c classifier) (changeorder.UnitSummary, error) {
	var none changeorder.UnitSummary

	doc, err := openPreview(display)
	if err != nil {
		return none, err
	}

	var steps stepList

	_, err = planread.Each(doc["steps"], changeorder.MaxSummaryChanges, "the list of steps",
		steps.add)
	if err != nil {
		return none, fmt.Errorf("read the steps of the preview: %w", err)
	}

	err = steps.checkCounts(doc["changeSummary"])
	if err != nil {
		return none, err
	}

	var changes planread.Summary

	for _, s := range steps.items {
		if err := ctx.Err(); err != nil {
			return none, fmt.Errorf("read the steps of the preview: %w", err)
		}

		if err := c.addChange(&changes, s); err != nil {
			return none, err
		}
	}

	return changeorder.UnitSummary{Changes: changes.Changes(), Outputs: nil, Drift: nil}, nil
}

// openPreview reads the document and checks that it is a complete preview.
func openPreview(display io.Reader) (map[string]json.RawMessage, error) {
	doc, err := planread.Open(display, planread.MaxBytes)
	if err != nil {
		return nil, fmt.Errorf("read the Pulumi preview: %w", err)
	}

	// The document has no format version. The destroy of an empty stack writes a
	// document with no steps at all, which looks like any other document, so the
	// reader refuses it.
	if planread.Missing(doc["steps"]) {
		return nil, fmt.Errorf("%w: it is not a Pulumi preview with steps", changeorder.ErrPlanFormat)
	}

	corrupt, err := planread.Flag(doc["maybeCorrupt"], "the mark of a corrupt preview")
	if err != nil {
		return nil, fmt.Errorf("read the Pulumi preview: %w", err)
	}

	if corrupt {
		return nil, fmt.Errorf("%w: Pulumi says that the preview can be corrupt", changeorder.ErrPlanFormat)
	}

	_, err = planread.Each(doc["diagnostics"], maxDiagnostics, "the list of diagnostics", checkDiagnostic)
	if err != nil {
		return nil, fmt.Errorf("read the diagnostics of the preview: %w", err)
	}

	return doc, nil
}

// checkDiagnostic refuses a diagnostic that stopped the preview. The CLI
// writes the document also after an error, with the steps up to the error.
func checkDiagnostic(raw json.RawMessage) error {
	fields, err := planread.Fields(raw, "a diagnostic")
	if err != nil {
		return err
	}

	severity, err := planread.Text(fields["severity"], "the severity of a diagnostic")
	if err != nil {
		return err
	}

	if severity == severityError {
		return fmt.Errorf("%w: Pulumi ended with an error, so the preview is not complete",
			changeorder.ErrPlanFormat)
	}

	return nil
}

// step is one step of a preview, or the steps of one replacement.
type step struct {
	urn                string
	oldState, newState map[string]json.RawMessage
	// ops holds the operations of the step, the first one first.
	ops []string
}

// realResource names one real resource. An old copy of a resource has the same
// URN and another ID, so its delete is never a part of the replacement of the
// live resource.
type realResource struct {
	urn, id string
}

// stepList collects the steps. The CLI can write a replacement as two or
// three steps on one real resource, and the list joins them.
type stepList struct {
	items []*step
	// counts holds the count of the steps of each operation.
	counts map[string]int
	// replacing holds the last replacement of each real resource.
	replacing map[realResource]*step
}

// add adds one item of the list of steps.
func (l *stepList) add(raw json.RawMessage) error {
	fields, err := planread.Fields(raw, "a step")
	if err != nil {
		return err
	}

	op, err := planread.Text(fields["op"], "the operation of a step")
	if err != nil {
		return err
	}

	next := &step{urn: "", oldState: nil, newState: nil, ops: []string{op}}

	next.urn, err = planread.Text(fields["urn"], "the URN of a step")
	if err != nil {
		return err
	}

	if op == "" || !urnText.MatchString(next.urn) {
		return fmt.Errorf("%w: a step has no operation or no URN", changeorder.ErrPlanFormat)
	}

	next.oldState, err = planread.Fields(fields["oldState"], "the old state of a step")
	if err != nil {
		return err
	}

	next.newState, err = planread.Fields(fields["newState"], "the new state of a step")
	if err != nil {
		return err
	}

	if l.counts == nil {
		l.counts, l.replacing = map[string]int{}, map[realResource]*step{}
	}

	l.counts[op]++

	l.place(next)

	return nil
}

// place joins the step to its replacement, or adds it to the list.
func (l *stepList) place(next *step) {
	op := next.ops[0]

	if !partOfReplace(op) {
		l.items = append(l.items, next)

		return
	}

	// A step with no old state tells no ID, so it joins no other step.
	resource := realResource{urn: next.urn, id: string(next.oldState["id"])}

	if first := l.replacing[resource]; next.oldState != nil && first.accepts(op) {
		first.join(next)

		return
	}

	if next.oldState != nil {
		l.replacing[resource] = next
	}

	l.items = append(l.items, next)
}

// checkCounts compares the steps with the counts that the CLI writes beside
// them. A count above the listed steps means that the document hides a step.
func (l *stepList) checkCounts(raw json.RawMessage) error {
	if planread.Missing(raw) && len(l.items) > 0 {
		return fmt.Errorf("%w: the preview has no count of its changes", changeorder.ErrPlanFormat)
	}

	err := planread.EachField(raw, maxOperations, "the count of the changes",
		func(op string, value json.RawMessage) error {
			var count int
			if err := json.Unmarshal(value, &count); err != nil || count < 0 {
				return fmt.Errorf("%w: a count of changes is not a count", changeorder.ErrPlanFormat)
			}

			if count > l.counts[op] {
				return fmt.Errorf("%w: the preview counts more changes than it lists", changeorder.ErrPlanFormat)
			}

			return nil
		})
	if err != nil {
		return fmt.Errorf("check the count of the changes: %w", err)
	}

	return nil
}

// partOfReplace reports whether op can be one of the steps of a replacement.
func partOfReplace(op string) bool {
	return makesReplacement(op) || op == opDeleteReplaced || op == opDiscardReplaced
}

// makesReplacement reports whether op makes the new resource of a replacement,
// or stands for the whole replacement.
func makesReplacement(op string) bool {
	switch op {
	case opReplace, opCreateReplacement, opReadReplacement, opImportReplacement:
		return true
	default:
		return false
	}
}

// accepts reports whether op is another step of the replacement s. A second
// step with the same operation is a change of its own, so the summary never
// hides a second delete.
func (s *step) accepts(op string) bool {
	return s != nil && !s.has(op)
}

// has reports whether s holds the operation op.
func (s *step) has(op string) bool {
	return slices.Contains(s.ops, op)
}

// join adds the step next to the replacement s.
func (s *step) join(next *step) {
	s.ops = append(s.ops, next.ops...)

	if s.oldState == nil {
		s.oldState = next.oldState
	}

	if s.newState == nil {
		s.newState = next.newState
	}
}

// addChange adds the change of one step. It leaves out a resource with no
// change.
func (c classifier) addChange(changes *planread.Summary, s *step) error {
	out, err := describe(s)
	if err != nil {
		return err
	}

	before, err := c.side(s, s.oldState, needsOld(out.Kind))
	if err != nil {
		return err
	}

	after, err := c.side(s, s.newState, needsNew(out.Kind))
	if err != nil {
		return err
	}

	values := planread.Compare(before, after)

	if out.Kind == "" {
		same, err := s.unchanged()
		if err != nil {
			return err
		}

		if same && !values.Differs {
			return nil
		}

		// Pulumi says that nothing changes, because the provider found no
		// difference. The provider decides again in the apply, when it knows each
		// value.
		out.Kind, out.ToolAction = changeorder.ChangeUnknown, s.ops[0]
	}

	if err := changes.Add(out, values); err != nil {
		return fmt.Errorf("add a step to the summary: %w", err)
	}

	return nil
}

// unchanged reports whether a refresh found the resource as the state has it.
// Each other step tells what it does by its operation and its inputs.
func (s *step) unchanged() (bool, error) {
	if s.ops[0] != opRefresh {
		return true, nil
	}

	var digests [2]planread.Digest

	for i, state := range []map[string]json.RawMessage{s.oldState, s.newState} {
		if state == nil {
			return false, nil
		}

		fields := make(map[string]any, len(state))

		for key, raw := range state {
			value, err := planread.Value(raw, "a state of a refresh")
			if err != nil {
				return false, fmt.Errorf("read a refresh of the preview: %w", err)
			}

			fields[key] = value
		}

		digests[i] = planread.DigestOf(fields)
	}

	return digests[0] == digests[1], nil
}

// side returns the classified inputs and options of one state. The inputs are
// what the program asks for. The CLI leaves a state out when it cannot write
// it, so a missing state that the operation needs is not "no value".
func (c classifier) side(s *step, state map[string]json.RawMessage, needed bool) (*planread.Node, error) {
	switch {
	case state == nil && needed:
		return planread.Unreadable(), nil
	case state == nil:
		return planread.Absent(), nil
	}

	inputs, err := planread.Value(state["inputs"], "the inputs of a resource")
	if err != nil {
		return nil, fmt.Errorf("read a step of the preview: %w", err)
	}

	values, ok := inputs.(map[string]any)
	if inputs != nil && !ok {
		return nil, fmt.Errorf("%w: the inputs of a resource are not an object", changeorder.ErrPlanFormat)
	}

	fields := map[string]*planread.Node{}
	if len(values) > 0 {
		fields["inputs"] = c.node(values)
	}

	for _, key := range s.optionKeys() {
		value, err := planread.Value(state[key], "an option of a resource")
		if err != nil {
			return nil, fmt.Errorf("read a step of the preview: %w", err)
		}

		if value = optionValue(key, value); value != nil {
			fields[key] = c.node(value)
		}
	}

	return planread.Object(fields), nil
}

// optionKeys returns the fields of a state, beside the inputs, that the summary
// compares. A new resource has no options to compare. An import shows the ID
// of the real resource that it takes.
func (s *step) optionKeys() []string {
	var keys []string

	if s.imports() {
		keys = append(keys, "importID")
	}

	if s.oldState != nil && s.newState != nil {
		keys = append(keys, "protect", "retainOnDelete", "deletedWith", "replaceWith", "ignoreChanges",
			"customTimeouts", "external", "parent", "provider")
	}

	return keys
}

// optionValue returns the value of an option, or nil for an option that is not
// set. The CLI writes some options that are not set as an empty value.
func optionValue(key string, value any) any {
	switch v := value.(type) {
	case bool:
		if !v {
			return nil
		}
	case string:
		// The text after the last "::" is the ID of the provider. It is not
		// known for a new provider, and the provider is a resource with a step of
		// its own.
		if name, _, ok := strings.CutLast(v, "::"); ok && key == "provider" {
			return name
		}

		if v == "" {
			return nil
		}
	case []any:
		if len(v) == 0 {
			return nil
		}
	case map[string]any:
		if len(v) == 0 {
			return nil
		}
	default:
	}

	return value
}

// needsOld reports whether a change of the kind has an old state. The empty
// kind is a resource with no change, which has both states.
func needsOld(kind changeorder.ChangeKind) bool {
	return slices.Contains([]changeorder.ChangeKind{
		changeorder.ChangeUpdate, changeorder.ChangeReplace, changeorder.ChangeDelete,
		changeorder.ChangeForget, changeorder.ChangeMove, "",
	}, kind)
}

// needsNew reports whether a change of the kind has a new state, with the rule
// of needsOld for the empty kind.
func needsNew(kind changeorder.ChangeKind) bool {
	return slices.Contains([]changeorder.ChangeKind{
		changeorder.ChangeCreate, changeorder.ChangeUpdate, changeorder.ChangeReplace, changeorder.ChangeRead,
		changeorder.ChangeImport, changeorder.ChangeMove, "",
	}, kind)
}

// describe returns the change of a step without its values. The kind is empty
// for a resource with no change.
func describe(s *step) (changeorder.ResourceChange, error) {
	var out changeorder.ResourceChange

	out.Address = s.urn

	for _, state := range []map[string]json.RawMessage{s.newState, s.oldState} {
		text, err := planread.Text(state["type"], "the type of a resource")
		if err != nil {
			return out, err
		}

		if out.Type == "" {
			out.Type = text
		}
	}

	previous, err := planread.Text(s.oldState["urn"], "the URN of a resource")
	if err != nil {
		return out, err
	}

	if previous != s.urn {
		out.MovedFrom = previous
	}

	out.Importing = s.imports()
	out.Kind = kindOf(s, out.MovedFrom)

	if out.Kind == changeorder.ChangeDelete {
		out.Deposed, err = s.deposed()
		if err != nil {
			return out, err
		}
	}

	if op := s.ops[0]; out.Kind == changeorder.ChangeUnknown && opWord.MatchString(op) {
		out.ToolAction = op
	}

	return out, nil
}

// imports reports whether s takes an existing real resource into the state.
func (s *step) imports() bool {
	return s.has(opImport) || s.has(opImportReplacement)
}

// deposed returns the ID of the real resource when the delete s is about an old copy that
// waits for its delete, or empty.
func (s *step) deposed() (string, error) {
	waits, err := planread.Flag(s.oldState["delete"], "the delete mark of a resource")
	if err != nil || !waits {
		return "", err
	}

	return planread.Text(s.oldState["id"], "the ID of a resource")
}

// kindOf returns the kind of a step, or empty for a resource with no change.
// An operation that it does not know is ChangeUnknown, and never "no change".
func kindOf(s *step, movedFrom string) changeorder.ChangeKind {
	if slices.ContainsFunc(s.ops, makesReplacement) {
		return changeorder.ChangeReplace
	}

	switch s.ops[0] {
	case opSame, opRefresh:
		return sameKind(movedFrom)
	case opCreate:
		return changeorder.ChangeCreate
	case opUpdate:
		return changeorder.ChangeUpdate
	case opRead:
		return changeorder.ChangeRead
	case opImport:
		return changeorder.ChangeImport
	case opDiscard:
		return changeorder.ChangeForget
	case opDelete, opDeleteReplaced, opDiscardReplaced, opRemovePendingReplace:
		return changeorder.ChangeDelete
	default:
		return changeorder.ChangeUnknown
	}
}

// sameKind returns the kind of a step that keeps the resource as it is: a move
// when the resource gets a new URN, or empty.
func sameKind(movedFrom string) changeorder.ChangeKind {
	if movedFrom != "" {
		return changeorder.ChangeMove
	}

	return ""
}
