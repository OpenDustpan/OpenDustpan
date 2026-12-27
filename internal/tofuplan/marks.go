package tofuplan

import (
	"slices"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/internal/plansummary"
)

// classifier turns the values of a plan into classified nodes.
type classifier struct {
	// reveal shows the values that the marks hide.
	reveal bool
	// plan holds the values that the plan marks as sensitive at some path, and
	// change the ones of the change that the reader reads now.
	plan, change secretSet
}

// newClassifier returns a classifier that knows no sensitive value yet.
func newClassifier() *classifier {
	return &classifier{
		reveal: false,
		plan:   secretSet{digests: map[planread.Digest]struct{}{}, short: false},
		change: secretSet{digests: map[planread.Digest]struct{}{}, short: true},
	}
}

// node classifies value with the marks and the unknown flags of OpenTofu. It
// shows a value only when the marks are present, have the shape of the value
// and mark no part of it. depth is 0 for a whole resource.
//
// OpenTofu writes the marks in the shape of the value: true for a sensitive
// value with all of its parts, false for a null, a text, a number or a boolean
// that is not sensitive, and an object or a list for an object or a list. An
// object leaves out each key whose mark is false.
func (c *classifier) node(depth int, value, marks, unknown any) *planread.Node {
	switch {
	case isTrue(unknown):
		return c.unknown(marks, unknown)
	case isTrue(marks) && !c.reveal:
		return hide(plansummary.MaskSensitive, value, unknown)
	}

	var out *planread.Node

	switch v := value.(type) {
	case map[string]any:
		out = c.object(depth, v, marks, unknown)
	case []any:
		out = c.list(depth, v, marks, unknown)
	default:
		return c.scalar(v, marks, unknown)
	}

	// The digest of a node covers its masked parts too, so a copy of a marked
	// list or object is found also when a part of it is masked. Hidden does not
	// read the parts again: that would cost the size of the value at each level.
	if !c.reveal && c.holds(out.Digest()) {
		return out.Hidden()
	}

	return out
}

// scalar classifies a null, a text, a number or a boolean.
func (c *classifier) scalar(value, marks, unknown any) *planread.Node {
	switch {
	case holdsTrue(unknown):
		return c.unknown(marks, unknown)
	case c.reveal:
		return planread.Scalar(value)
	case !isFalse(marks):
		return planread.Masked(plansummary.MaskUnclassified, value)
	case slices.ContainsFunc(copyTexts(value), c.holdsText):
		return planread.Masked(plansummary.MaskSensitive, value)
	default:
		return planread.Scalar(value)
	}
}

// object classifies each field of an object.
func (c *classifier) object(depth int, value map[string]any, marks, unknown any) *planread.Node {
	markOf, marked := marks.(map[string]any)

	open, ok := unknown.(map[string]any)

	if c.keyCopiesSecret(depth, value) || c.keyCopiesSecret(depth, open) {
		return hide(plansummary.MaskSensitive, value, unknown)
	}

	if !ok && holdsTrue(unknown) {
		return c.unknown(marks, unknown)
	}

	if !c.reveal && (!marked || !fits(markOf, value, open)) {
		return hide(plansummary.MaskUnclassified, value, unknown)
	}

	out := make(map[string]*planread.Node, len(value)+len(open))

	for key, item := range value {
		out[key] = c.node(depth+1, item, markAt(markOf, key), open[key])
	}

	for key, flag := range open {
		if _, known := value[key]; !known && holdsTrue(flag) {
			out[key] = c.node(depth+1, nil, markAt(markOf, key), flag)
		}
	}

	return planread.Object(out)
}

// list classifies each item of a list.
func (c *classifier) list(depth int, value []any, marks, unknown any) *planread.Node {
	markOf, ok := marks.([]any)
	if (!ok || len(markOf) != len(value)) && !c.reveal {
		return hide(plansummary.MaskUnclassified, value, unknown)
	}

	open, ok := unknown.([]any)
	if !ok || len(open) != len(value) {
		if holdsTrue(unknown) {
			return c.unknown(marks, unknown)
		}

		// The flags say that nothing is open. The items do not get them, so
		// that no level reads the same flags again.
		open = nil
	}

	out := make([]*planread.Node, len(value))

	for i, item := range value {
		var mark, flag any

		if i < len(markOf) {
			mark = markOf[i]
		}

		if i < len(open) {
			flag = open[i]
		}

		out[i] = c.node(depth+1, item, mark, flag)
	}

	return planread.List(out)
}

// unknown returns the node of a value that the plan leaves open, in full or in
// a part that the reader cannot place. The marks can still hide the other side.
func (c *classifier) unknown(marks, unknown any) *planread.Node {
	if holdsTrue(marks) && !c.reveal {
		return planread.SensitiveUnknown(countTrue(unknown))
	}

	return planread.Unknown(countTrue(unknown))
}

// hide returns the masked node of value. A value with an unknown part stays
// unknown, so that a mask never hides that the plan leaves something open.
func hide(reason plansummary.MaskReason, value, unknown any) *planread.Node {
	if open := countTrue(unknown); open > 0 {
		return planread.MaskedUnknown(reason, open, holdsKnown(value))
	}

	return planread.Masked(reason, value)
}

// holdsKnown reports whether value holds something that is not null. OpenTofu
// writes an unknown part as null or leaves it out.
func holdsKnown(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for _, item := range v {
			if holdsKnown(item) {
				return true
			}
		}

		return false
	case []any:
		return slices.ContainsFunc(v, holdsKnown)
	default:
		return v != nil
	}
}

// markAt returns the mark of one key. OpenTofu leaves out a mark that is
// false.
func markAt(marks map[string]any, key string) any {
	mark, ok := marks[key]
	if !ok {
		return false
	}

	return mark
}

// fits reports whether each mark that hides something is on a field that the
// plan has. A mark with no field means that the marks belong to another value.
func fits(marks, value, open map[string]any) bool {
	for key, mark := range marks {
		_, known := value[key]
		_, unknown := open[key]

		if !known && !unknown && holdsTrue(mark) {
			return false
		}
	}

	return true
}

// isTrue reports whether v is the boolean true.
func isTrue(v any) bool {
	flag, ok := v.(bool)

	return ok && flag
}

// isFalse reports whether v is the boolean false. A missing mark is not false.
func isFalse(v any) bool {
	flag, ok := v.(bool)

	return ok && !flag
}

// holdsTrue reports whether v is true or holds a true at any depth.
func holdsTrue(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for _, item := range v {
			if holdsTrue(item) {
				return true
			}
		}

		return false
	case []any:
		return slices.ContainsFunc(v, holdsTrue)
	default:
		return isTrue(v)
	}
}

// countTrue counts the parts of v that are true.
func countTrue(v any) int {
	count := 0

	switch v := v.(type) {
	case map[string]any:
		for _, item := range v {
			count += countTrue(item)
		}
	case []any:
		for _, item := range v {
			count += countTrue(item)
		}
	default:
		if isTrue(v) {
			count = 1
		}
	}

	return count
}
