package tofuplan

import (
	"encoding/json"
	"fmt"
	"maps"
	"strconv"

	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/internal/plansummary"
)

const (
	// minCopyLength is the shortest text or number that hides its copies in the
	// whole plan. A shorter one, for example "a" or 22, is in too many places.
	// It still hides its copies in its own resource.
	minCopyLength = 4
	// maxSecrets is the most sensitive values of one plan.
	maxSecrets = 500_000
	// dataType is the type of the resource that repeats its input as its
	// output.
	dataType = "terraform_data"
)

// secretSet holds the digests of values that a plan marks as sensitive.
// OpenTofu does not mark each copy of a sensitive value: a provider can return
// a sensitive argument as an attribute that is not sensitive.
type secretSet struct {
	digests map[planread.Digest]struct{}
	// short also takes a text, a number or a boolean of any length, and the
	// keys of an object.
	short bool
}

// add records value and each value in it. It leaves out an empty value, which
// tells nothing.
func (s *secretSet) add(value any) {
	planread.Digests(value, func(item any, digest planread.Digest) {
		switch v := item.(type) {
		case map[string]any:
			s.addParent(len(v), digest)
			s.addKeys(v)
		case []any:
			s.addParent(len(v), digest)
		default:
			for _, text := range copyTexts(v) {
				s.addText(text)
			}
		}
	})
}

// addParent records a list or an object of count parts.
func (s *secretSet) addParent(count int, digest planread.Digest) {
	if count > 0 {
		s.digests[digest] = struct{}{}
	}
}

// addKeys records the keys of an object.
func (s *secretSet) addKeys(value map[string]any) {
	if !s.short {
		return
	}

	for key := range value {
		s.addText(key)
	}
}

// addText records one text.
func (s *secretSet) addText(text string) {
	if text != "" && (s.short || len(text) >= minCopyLength) {
		s.digests[planread.DigestOf(text)] = struct{}{}
	}
}

// learn records each part of value that marks hides. A part whose marks have
// another shape is hidden too, so it is recorded.
func (s *secretSet) learn(value, marks any) {
	switch m := marks.(type) {
	case nil:
	case bool:
		if m {
			s.add(value)
		}
	case map[string]any:
		v, ok := value.(map[string]any)
		if !ok {
			s.add(value)

			return
		}

		for key, mark := range m {
			s.learn(v[key], mark)
		}
	case []any:
		v, ok := value.([]any)
		if !ok || len(v) != len(m) {
			s.add(value)

			return
		}

		for i, mark := range m {
			s.learn(v[i], mark)
		}
	default:
		s.add(value)
	}
}

// learnPlan records a value of the plan. It refuses a plan with too many
// sensitive values.
func (c *classifier) learnPlan(value, marks any) error {
	c.plan.learn(value, marks)

	if len(c.plan.digests) > maxSecrets {
		return fmt.Errorf("%w: it has more than %d sensitive values", plansummary.ErrPlanTooLarge, maxSecrets)
	}

	return nil
}

// learnChange records the sensitive values of one change, and forgets the ones
// of the change before.
func (c *classifier) learnChange(change *rawChange) {
	clear(c.change.digests)
	c.change.learn(change.before, change.beforeMarks)
	c.change.learn(change.after, change.afterMarks)
}

// holds reports whether digest is the digest of a sensitive value.
func (c *classifier) holds(digest planread.Digest) bool {
	_, inPlan := c.plan.digests[digest]
	_, inChange := c.change.digests[digest]

	return inPlan || inChange
}

// holdsText reports whether text is a sensitive value.
func (c *classifier) holdsText(text string) bool {
	return c.holds(planread.DigestOf(text))
}

// keyCopiesSecret reports whether a key of value is a sensitive value. The keys
// of a resource, at the depth 0, are the names of its attributes. The keys
// below them can come from a sensitive value.
func (c *classifier) keyCopiesSecret(depth int, value map[string]any) bool {
	if c.reveal || depth == 0 {
		return false
	}

	for key := range value {
		if c.holdsText(key) {
			return true
		}
	}

	return false
}

// copyTexts returns the texts that stand for a text, a number or a boolean. A
// number also has the text of its value, so that 1000000 and 1e6 are copies.
func copyTexts(value any) []string {
	switch v := value.(type) {
	case string:
		return []string{v}
	case bool:
		return []string{strconv.FormatBool(v)}
	case json.Number:
		number, err := v.Float64()
		if err != nil {
			return []string{v.String()}
		}

		return []string{v.String(), strconv.FormatFloat(number, 'f', -1, 64)}
	default:
		return nil
	}
}

// dataMarks returns the marks of one side of a resource. A terraform_data
// resource repeats its input as its output, and OpenTofu marks only the input.
func dataMarks(resourceType string, value, marks any) any {
	fields, isObject := value.(map[string]any)
	markOf, marked := marks.(map[string]any)

	if !isObject || !marked || resourceType != dataType || fields["output"] == nil ||
		!holdsTrue(markOf["input"]) || holdsTrue(markOf["output"]) {
		return marks
	}

	out := maps.Clone(markOf)
	out["output"] = markOf["input"]

	return out
}
