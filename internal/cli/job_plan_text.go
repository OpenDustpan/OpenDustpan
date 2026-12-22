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

// text returns the summary for a person. The plan comes from a runner, which
// can write any text into it. So each text of the plan is ASCII, and only a
// value can hold a space. The last lines repeat the counts, because the end of
// the output is what stays on the screen.
func (p *jobPlan) text(job string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "Plan %s of job %s (%s)\n", nameText(p.Binding.Plan), job, nameText(p.Tool))
	fmt.Fprintf(&b, "Created: %s\n", p.CreatedAt.UTC().Format(time.RFC3339))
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
		fmt.Fprintf(&b, "Values that the plan does not hold, and that can also be unknown: %d\n", n)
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

		fmt.Fprintf(b, "    %s: %s -> %s\n", path, v.Before.text(), v.After.text())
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

	// The address of an OpenTofu resource and of a Pulumi resource normally
	// holds the type. A type that it does not hold is a fact of its own.
	if c.Type != "" && !strings.Contains(c.Address, c.Type) {
		facts = append(facts, "type "+nameText(c.Type))
	}

	for _, fact := range []struct{ name, value string }{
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
	case "value":
		return valueText(s.Value)
	case "masked":
		return "(masked: " + nameText(s.Reason) + ")"
	case "unknown":
		return "(unknown until the apply)"
	case "absent":
		return "(no value)"
	case "omitted":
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

// valueText returns the JSON text of a value: one line of ASCII with no two
// spaces side by side, cut after maxShownValue characters. With more spaces, a
// value could fill the line of a terminal and start a line that looks like one
// of the command.
func valueText(value jsontext.Value) string {
	line := value.Clone()
	if err := line.Compact(); err != nil {
		return "(not a JSON value)"
	}

	text := strings.ReplaceAll(asciiJSON(string(line)), "  ", ` \u0020`)
	if len(text) <= maxShownValue {
		return text
	}

	return fmt.Sprintf("%s... (cut: %d more characters)", text[:maxShownValue], len(text)-maxShownValue)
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
