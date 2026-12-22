// Package pulumiplan reads the plan-display part of a Pulumi job as a plan
// summary. The part is the document that `pulumi preview --json` writes.
package pulumiplan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/stack"
)

// maxDiagnostics is the most diagnostics of one preview.
const maxDiagnostics = 100_000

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

	var changes planread.Summary

	for _, s := range steps.items {
		if err := ctx.Err(); err != nil {
			return none, fmt.Errorf("read the steps of the preview: %w", err)
		}

		if err := c.addChange(&changes, s); err != nil {
			return none, err
		}
	}

	return changeorder.UnitSummary{Changes: changes.Changes(), Outputs: 0, Drift: 0}, nil
}

// openPreview reads the document and checks that it is a complete preview.
func openPreview(display io.Reader) (map[string]json.RawMessage, error) {
	doc, err := planread.Open(display, planread.MaxBytes)
	if err != nil {
		return nil, fmt.Errorf("read the Pulumi preview: %w", err)
	}

	// The document has no format version. A preview always has a step for the
	// stack, also when it changes nothing.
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

// stepList collects the steps. The CLI can write a replacement as two or
// three steps with one URN, and the list joins them.
type stepList struct {
	items []*step
	// replacing holds the last replacement of each URN.
	replacing map[string]*step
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

	if !partOfReplace(op) {
		l.items = append(l.items, next)

		return nil
	}

	if first := l.replacing[next.urn]; first.accepts(op) {
		first.join(next)

		return nil
	}

	if l.replacing == nil {
		l.replacing = map[string]*step{}
	}

	l.replacing[next.urn] = next
	l.items = append(l.items, next)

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
	if err != nil || out.Kind == "" {
		return err
	}

	before, err := c.side(s.oldState, needsOld(out.Kind))
	if err != nil {
		return err
	}

	after, err := c.side(s.newState, needsNew(out.Kind))
	if err != nil {
		return err
	}

	if err := changes.Add(out, planread.Compare(before, after)); err != nil {
		return fmt.Errorf("add a step to the summary: %w", err)
	}

	return nil
}

// side returns the classified inputs of one state. The inputs are what the
// program asks for. The CLI leaves a state out when it cannot write it, so a
// missing state that the operation needs is masked, and never "no value".
func (c classifier) side(state map[string]json.RawMessage, needed bool) (*planread.Node, error) {
	switch {
	case state == nil && needed:
		return planread.Masked(changeorder.MaskUnclassified, nil), nil
	case state == nil:
		return planread.Absent(), nil
	}

	inputs, err := planread.Value(state["inputs"], "the inputs of a resource")
	if err != nil {
		return nil, fmt.Errorf("read a step of the preview: %w", err)
	}

	if inputs == nil {
		return planread.Object(nil), nil
	}

	fields, ok := inputs.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: the inputs of a resource are not an object", changeorder.ErrPlanFormat)
	}

	return c.node(fields), nil
}

// needsOld reports whether a change of the kind has an old state.
func needsOld(kind changeorder.ChangeKind) bool {
	switch kind { //nolint:exhaustive // each other kind makes or reads a resource, or is not known
	case changeorder.ChangeUpdate, changeorder.ChangeReplace, changeorder.ChangeDelete,
		changeorder.ChangeForget, changeorder.ChangeMove:
		return true
	default:
		return false
	}
}

// needsNew reports whether a change of the kind has a new state.
func needsNew(kind changeorder.ChangeKind) bool {
	switch kind { //nolint:exhaustive // each other kind removes a resource, or is not known
	case changeorder.ChangeCreate, changeorder.ChangeUpdate, changeorder.ChangeReplace, changeorder.ChangeRead,
		changeorder.ChangeImport, changeorder.ChangeMove:
		return true
	default:
		return false
	}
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

	out.Importing = s.has(opImport) || s.has(opImportReplacement)
	out.Kind = kindOf(s, out.MovedFrom)

	if op := s.ops[0]; out.Kind == changeorder.ChangeUnknown && opWord.MatchString(op) {
		out.ToolAction = op
	}

	return out, nil
}

// kindOf returns the kind of a step, or empty for a resource with no change.
// An operation that it does not know is ChangeUnknown, and never "no change".
func kindOf(s *step, movedFrom string) changeorder.ChangeKind {
	if slices.ContainsFunc(s.ops, makesReplacement) {
		return changeorder.ChangeReplace
	}

	switch s.ops[0] {
	case opSame:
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
