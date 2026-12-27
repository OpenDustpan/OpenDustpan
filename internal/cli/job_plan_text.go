package cli

import (
	"encoding/json/jsontext"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// maxShownValue is the most characters of one value in the text output. A
// longer value could push other lines off the screen.
const maxShownValue = 200

// sameShown is the number of equal characters that show before the first
// difference of two long values.
const sameShown = 40

// The states of a value that the command handles apart from the others.
const (
	stateValue   = "value"
	stateOmitted = "omitted"
)

// text returns the summary for a person. The plan comes from a runner, which
// can write any text into it. So each text of the plan is ASCII and has no
// space: it can never look like the words of the command, also when a terminal
// folds the lines. The last lines repeat the counts, because the end of the
// output is what stays on the screen.
func (p *jobPlan) text(job string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "Plan %s of job %s (%s)\n", nameText(p.Binding.Plan), job, nameText(p.Tool))
	fmt.Fprintf(&b, "Created: %s\n", p.CreatedAt.UTC().Format(time.RFC3339))
	if p.ExpiresAt != nil {
		fmt.Fprintf(&b, "Expires: %s\n", p.ExpiresAt.UTC().Format(time.RFC3339))
	}

	fmt.Fprintf(&b, "State version: %s\n", nameText(p.Binding.StateVersion))
	fmt.Fprintf(&b, "SHA-256 of the readable plan: %s\n", nameText(p.Binding.DisplaySHA256))
	fmt.Fprintf(&b, "SHA-256 of the plan to apply: %s\n", nameText(p.Binding.ApplySHA256))

	for i := range p.Changes {
		p.Changes[i].write(&b)
	}

	fmt.Fprintf(&b, "\nEnd of plan %s\n", nameText(p.Binding.Plan))
	fmt.Fprintf(&b, "Changes: %s\n", p.Counts.text())
	fmt.Fprintf(&b, "Changes that need attention: %d\n", p.NeedsAttention)
	fmt.Fprintf(&b, "Values that are unknown until the apply: %d\n", p.UnknownValues)

	if n := p.notStored(); n > 0 {
		fmt.Fprintf(&b, "Listed values that the plan does not hold, and that can also be unknown: %d\n", n)
	}

	fmt.Fprintf(&b, "Outputs that change (not listed): %s\n", countText(p.NotListed.Outputs))
	fmt.Fprintf(&b, "Resources with drift (not listed): %s\n", countText(p.NotListed.Drift))

	return b.String()
}

// notStored counts the listed values that the tool left out of the plan.
func (p *jobPlan) notStored() int {
	count := 0

	for i := range p.Changes {
		for j := range p.Changes[i].Values {
			if p.Changes[i].Values[j].After.Reason == "not-stored" {
				count++
			}
		}
	}

	return count
}

// countText returns the text of a count that the plan may not tell.
func countText(count *int) string {
	if count == nil {
		return "the plan does not tell"
	}

	return strconv.Itoa(*count)
}

// text returns the kinds that the plan has, each with its count.
func (c *jobPlanCounts) text() string {
	parts := make([]string, 0, 1)

	for _, kind := range []struct {
		name  string
		count int
	}{
		{"delete", c.Delete},
		{"replace", c.Replace},
		{"forget", c.Forget},
		{"move", c.Move},
		{"import", c.Import},
		{"unknown", c.Unknown},
		{"create", c.Create},
		{"update", c.Update},
		{"read", c.Read},
	} {
		if kind.count > 0 {
			parts = append(parts, strconv.Itoa(kind.count)+" "+kind.name)
		}
	}

	if len(parts) == 0 {
		return "none"
	}

	return strings.Join(parts, ", ")
}

// write adds the lines of one change. A change that needs attention starts with
// an exclamation mark.
func (c *jobPlanChange) write(b *strings.Builder) {
	mark := " "
	if c.NeedsAttention {
		mark = "!"
	}

	fmt.Fprintf(b, "\n%s %s %s%s\n", mark, nameText(c.Kind), nameText(c.Address), c.facts())

	for i := range c.Values {
		v := &c.Values[i]
		path := "(the whole resource)"

		if v.Path != "" {
			path = nameText(v.Path)
		}

		sides := v.texts()
		fmt.Fprintf(b, "    %s: %s -> %s\n", path, sides[0], sides[1])
	}

	if c.ValuesOmitted > 0 {
		fmt.Fprintf(b, "    values that are not listed: %d\n", c.ValuesOmitted)
	}

	if c.UnknownValues > 0 {
		fmt.Fprintf(b, "    values of this change that are unknown until the apply: %d\n", c.UnknownValues)
	}

	if len(c.Values) == 0 && c.ValuesOmitted == 0 {
		b.WriteString("    the plan lists no value for this change\n")
	}
}

// facts returns the other facts of a change, in parentheses.
func (c *jobPlanChange) facts() string {
	var facts []string

	for _, fact := range []struct{ name, value string }{
		{"type ", c.Type},
		{"", c.ReplaceOrder},
		{"moved from ", c.MovedFrom},
		{"old copy ", c.Deposed},
		{"the tool says ", c.ToolAction},
	} {
		if fact.value != "" {
			facts = append(facts, fact.name+nameText(fact.value))
		}
	}

	if c.Importing {
		facts = append(facts, "also imports")
	}

	if len(facts) == 0 {
		return ""
	}

	return " (" + strings.Join(facts, ", ") + ")"
}

// text returns one side of a value. A state that the command does not know
// shows as its name, and never as a value.
func (s *jobPlanSide) text() string {
	switch s.State {
	case stateValue:
		return cutText(valueText(s.Value), 0)
	case "masked":
		return "(masked: " + nameText(s.Reason) + ")"
	case "unknown":
		switch {
		case s.HiddenPart && s.Reason == "":
			return "(a part is unknown until the apply, and the plan holds the other part)"
		case s.HiddenPart:
			return "(masked: " + nameText(s.Reason) + ", and a part is unknown until the apply)"
		case s.Reason != "":
			return "(unknown until the apply, and masked: " + nameText(s.Reason) + ")"
		default:
			return "(unknown until the apply)"
		}
	case "absent":
		return "(no value)"
	case stateOmitted:
		return fmt.Sprintf("(too large to show: %d bytes)", s.Size)
	default:
		return "(state " + nameText(s.State) + ")"
	}
}

// nameText returns a name of the plan, for example an address or a path. A name
// with a character that a usual name does not have is in quotes, with escapes
// and with no space. So a name can never look like two words of the output.
func nameText(s string) string {
	usual := s != "" && s[0] != '"'

	for i := 0; i < len(s) && usual; i++ {
		c := s[i]
		usual = c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.IndexByte(`._-/:[]"@$~+=#%*{}|`, c) >= 0
	}

	if usual {
		return s
	}

	return strings.ReplaceAll(strconv.QuoteToASCII(s), " ", `\x20`)
}

// texts returns the two sides of a value. When the sides of a long value start
// with the same text, the cut leaves out that start, so that the difference
// shows.
func (v *jobPlanValue) texts() [2]string {
	if v.Before.State == stateOmitted && v.After.State == stateOmitted {
		return [2]string{v.Before.text(), v.After.text() + " (the two values differ)"}
	}

	if v.Before.State != stateValue || v.After.State != stateValue {
		return [2]string{v.Before.text(), v.After.text()}
	}

	before, after := valueText(v.Before.Value), valueText(v.After.Value)

	same := 0
	for same < min(len(before), len(after)) && before[same] == after[same] {
		same++
	}

	start := 0
	if max(len(before), len(after)) > maxShownValue && same > maxShownValue/2 {
		start = escapeStart(before, same-sameShown)
	}

	out := [2]string{cutText(before, start), cutText(after, start)}

	// The first difference must not hide that there is another one.
	restBefore, restAfter := before[shownEnd(before, start):], after[shownEnd(after, start):]
	if restBefore != "" && restAfter != "" && restBefore != restAfter {
		out[1] += " (the characters that are not shown differ too)"
	}

	return out
}

// shownEnd returns the end of the part of text that shows from start.
func shownEnd(text string, start int) int {
	if len(text)-start <= maxShownValue {
		return len(text)
	}

	return escapeStart(text, start+maxShownValue)
}

// escapeStart returns at, or the start of the escape of JSON that at is in. A
// part of an escape would read as other characters.
func escapeStart(text string, at int) int {
	i := 0

	for i < at {
		step := 1

		if text[i] == '\\' {
			step = len(`\n`)

			if text[i+1] == 'u' {
				step = len(`\u0020`)
			}
		}

		if i+step > at {
			break
		}

		i += step
	}

	return i
}

// valueText returns the JSON text of a value: one line of ASCII with no space.
// With spaces, a value could fill the line of a terminal and start a line that
// looks like one of the command.
func valueText(value jsontext.Value) string {
	line := value.Clone()
	if err := line.Compact(); err != nil {
		return "(not a JSON value)"
	}

	return strings.ReplaceAll(asciiJSON(string(line)), " ", `\u0020`)
}

// cutText returns at most maxShownValue characters of text from start, and says
// how much it left out. The text has no space, so it cannot look like the note.
func cutText(text string, start int) string {
	end := shownEnd(text, start)
	shown := text[start:end]

	if start > 0 {
		shown = fmt.Sprintf("(%d characters are the same) %s", start, shown)
	}

	if end < len(text) {
		shown += fmt.Sprintf(" (%d more characters, see --output json)", len(text)-end)
	}

	return shown
}

// asciiJSON returns a JSON text with each character that is not visible ASCII
// or a space as an escape of JSON. Such a character can be only in a string of
// the text, so the document stays the same.
func asciiJSON(s string) string {
	var b strings.Builder

	for _, r := range s {
		switch {
		case r >= ' ' && r < 0x7f:
			b.WriteRune(r)
		case r > 0xffff && r <= utf8.MaxRune:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, high, low)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}

	return b.String()
}
