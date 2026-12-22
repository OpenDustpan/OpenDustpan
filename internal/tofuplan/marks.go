package tofuplan

import (
	"encoding/json"
	"slices"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/pkg/changeorder"
)

// minCopyLength is the shortest text or number that hides its copies. A
// shorter one, for example "a" or 22, is in too many places of a plan.
const minCopyLength = 4

// classifier turns the values of a plan into classified nodes.
type classifier struct {
	// reveal shows the values that the marks hide.
	reveal bool
	// secrets holds each text and number that the plan marks as sensitive at
	// some path. OpenTofu does not mark each copy of a sensitive value: a
	// provider can return a sensitive argument as an attribute that is not
	// sensitive.
	secrets map[string]struct{}
}

// node classifies value with the marks and the unknown flags of OpenTofu. It
// shows a value only when the marks are present, have the shape of the value
// and mark no part of it.
//
// OpenTofu writes the marks in the shape of the value: true for a sensitive
// value with all of its parts, false for a null, a text, a number or a boolean
// that is not sensitive, and an object or a list for an object or a list. An
// object leaves out each key whose mark is false.
func (c *classifier) node(value, marks, unknown any) *planread.Node {
	switch {
	case isTrue(unknown):
		return c.unknown(marks)
	case isTrue(marks) && !c.reveal:
		return hide(changeorder.MaskSensitive, value, unknown)
	}

	switch v := value.(type) {
	case map[string]any:
		return c.object(v, marks, unknown)
	case []any:
		return c.list(v, marks, unknown)
	default:
		return c.scalar(v, marks, unknown)
	}
}

// scalar classifies a null, a text, a number or a boolean.
func (c *classifier) scalar(value, marks, unknown any) *planread.Node {
	switch {
	case holdsTrue(unknown):
		return c.unknown(marks)
	case c.reveal:
		return planread.Scalar(value)
	case !isFalse(marks):
		return planread.Masked(changeorder.MaskUnclassified, value)
	case c.copiesSecret(value):
		return planread.Masked(changeorder.MaskSensitive, value)
	default:
		return planread.Scalar(value)
	}
}

// object classifies each field of an object.
func (c *classifier) object(value map[string]any, marks, unknown any) *planread.Node {
	markOf, marked := marks.(map[string]any)

	if !c.reveal && c.keyCopiesSecret(value) {
		return hide(changeorder.MaskSensitive, value, unknown)
	}

	open, ok := unknown.(map[string]any)
	if !ok && holdsTrue(unknown) {
		return c.unknown(marks)
	}

	if !c.reveal && (!marked || !fits(markOf, value, open)) {
		return hide(changeorder.MaskUnclassified, value, unknown)
	}

	out := make(map[string]*planread.Node, len(value)+len(open))

	for key, item := range value {
		out[key] = c.node(item, markAt(markOf, key), open[key])
	}

	for key, flag := range open {
		if _, known := value[key]; !known && holdsTrue(flag) {
			out[key] = c.node(nil, markAt(markOf, key), flag)
		}
	}

	return planread.Object(out)
}

// list classifies each item of a list.
func (c *classifier) list(value []any, marks, unknown any) *planread.Node {
	markOf, ok := marks.([]any)
	if (!ok || len(markOf) != len(value)) && !c.reveal {
		return hide(changeorder.MaskUnclassified, value, unknown)
	}

	open, ok := unknown.([]any)
	if (!ok || len(open) != len(value)) && holdsTrue(unknown) {
		return c.unknown(marks)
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

		out[i] = c.node(item, mark, flag)
	}

	return planread.List(out)
}

// unknown returns the node of a value that the plan leaves open, in full or in
// a part that the reader cannot place. The marks can still hide the other side.
func (c *classifier) unknown(marks any) *planread.Node {
	if holdsTrue(marks) && !c.reveal {
		return planread.SensitiveUnknown()
	}

	return planread.Unknown()
}

// hide returns the masked node of value. A value with an unknown part stays
// unknown, so that a mask never hides that the plan leaves something open.
func hide(reason changeorder.MaskReason, value, unknown any) *planread.Node {
	if holdsTrue(unknown) {
		return planread.SensitiveUnknown()
	}

	return planread.Masked(reason, value)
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

// copiesSecret reports whether value is equal to a text or a number that the
// plan marks as sensitive at some path.
func (c *classifier) copiesSecret(value any) bool {
	text, ok := copyText(value)
	if !ok {
		return false
	}

	_, found := c.secrets[text]

	return found
}

// keyCopiesSecret reports whether a key of value is equal to a value that the
// plan marks as sensitive.
func (c *classifier) keyCopiesSecret(value map[string]any) bool {
	for key := range value {
		if c.copiesSecret(key) {
			return true
		}
	}

	return false
}

// learn records each text and number of value that marks hides.
func (c *classifier) learn(value, marks any) {
	if isTrue(marks) {
		c.learnAll(value)

		return
	}

	switch v := value.(type) {
	case map[string]any:
		if markOf, ok := marks.(map[string]any); ok {
			for key, item := range v {
				c.learn(item, markOf[key])
			}
		}
	case []any:
		if markOf, ok := marks.([]any); ok {
			for i := range min(len(v), len(markOf)) {
				c.learn(v[i], markOf[i])
			}
		}
	default:
	}
}

// learnAll records each text and number of value.
func (c *classifier) learnAll(value any) {
	switch v := value.(type) {
	case map[string]any:
		for _, item := range v {
			c.learnAll(item)
		}
	case []any:
		for _, item := range v {
			c.learnAll(item)
		}
	default:
		if text, ok := copyText(v); ok {
			c.secrets[text] = struct{}{}
		}
	}
}

// copyText returns the text of value when it is long enough to hide its
// copies.
func copyText(value any) (string, bool) {
	var text string

	switch v := value.(type) {
	case string:
		text = v
	case json.Number:
		text = v.String()
	default:
	}

	return text, len(text) >= minCopyLength
}
