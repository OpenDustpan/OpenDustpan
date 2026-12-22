package planreport

import (
	"cmp"
	"fmt"
	"html"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/forge"
)

const (
	tableHead = "| Stack or workspace | Plan | Create | Update | Replace | Delete | Resources | Details |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n"
	listOpen  = "<details><summary>Show</summary>"
	listClose = "</details>"
	noList    = "-"
	shortSHA  = 12
	// halfShownText is the most bytes that the comment shows of the start and of
	// the end of a name or an address.
	halfShownText = 100
	moreFormat    = "<br>and %d more. Open the details."
	rowsFormat    = "\n%d more stacks and workspaces are not in this table, because the comment is too long.\n"
	// reservedBytes keeps room for the notice of the rows that do not fit.
	reservedBytes = 200
)

// Comment returns the plan comment as Markdown, with at most MaxCommentBytes
// bytes. When the text is too long, it cuts the lists of resources first and then
// the rows, and it says how many it left out. Units with no good
// plan come first, then the units that wait for a preview approval.
//
// A unit name and a resource address come from code that a stranger may have
// written. Comment encodes them, so that they add no link, no mention, no table
// cell and no markup.
func (r *Report) Comment() string {
	var b strings.Builder

	fmt.Fprintf(&b, "### Plans of %s\n\n", code(cutText(r.commit, shortSHA)))
	fmt.Fprintf(&b, "%s\n\n", r.headline(code(r.tally().approvers)))

	if len(r.units) == 0 {
		return b.String()
	}

	b.WriteString(tableHead)

	rows := r.rows()
	shown, room := fitRows(rows, MaxCommentBytes-reservedBytes-b.Len())

	for i := range shown {
		// Each row gets an equal part of the room that is left, so that one long
		// list does not hide the lists of the other units.
		list := shown[i].unit.resourceList(room / (len(shown) - i))
		room -= len(list) - len(shown[i].unit.shortList())

		b.WriteString(shown[i].before + list + shown[i].after)
	}

	if left := len(rows) - len(shown); left > 0 {
		fmt.Fprintf(&b, rowsFormat, left)
	}

	return b.String()
}

// row is one line of the table, without its list of resources.
type row struct {
	unit          *Unit
	before, after string
}

// rows returns the rows: first the units with no good plan, then the units that
// wait for a preview approval, then the others.
func (r *Report) rows() []row {
	const (
		rankBad = iota
		rankWaits
		rankOther
	)

	rank := func(u *Unit) int {
		switch {
		case u.status() == forge.StatusFailure:
			return rankBad
		case u.State == StateNeedsApproval:
			return rankWaits
		default:
			return rankOther
		}
	}

	out := make([]row, 0, len(r.units))
	for i := range r.units {
		out = append(out, r.units[i].row())
	}

	slices.SortStableFunc(out, func(a, b row) int { return cmp.Compare(rank(a.unit), rank(b.unit)) })

	return out
}

// fitRows returns the rows that fit in room with no list of resources, and the
// room that they leave.
func fitRows(rows []row, room int) ([]row, int) {
	for i := range rows {
		n := len(rows[i].before) + len(rows[i].unit.shortList()) + len(rows[i].after)
		if n > room {
			return rows[:i], room
		}

		room -= n
	}

	return rows, room
}

// row returns the line of u.
func (u *Unit) row() row {
	state := sentence(u.stateText(code(u.Approvers)))
	if u.ApprovalDue {
		state += ". Waits for an approval"
	}

	return row{
		unit:   u,
		before: fmt.Sprintf("| %s | %s | %s | ", code(shorten(u.Name)), state, u.counts()),
		after:  " | <a href=\"" + escape(u.URL) + "\">Open</a> |\n",
	}
}

// counts returns the four cells with the number of changes. A plan that is not at
// a good end has no known count, so its cells do not show zero.
func (u *Unit) counts() string {
	if u.status() != forge.StatusSuccess {
		return strings.Join([]string{noList, noList, noList, noList}, " | ")
	}

	n := map[string]int{}
	for i := range u.Changes {
		n[kindWord(u.Changes[i].Kind)]++
	}

	return fmt.Sprintf("%d | %d | %d | %d", n["create"], n["update"], n["replace"], n["delete"])
}

// shortList is the cell of the resources with no list. It never hides that there
// are resources.
func (u *Unit) shortList() string {
	switch {
	case len(u.Changes) > 0:
		return fmt.Sprintf("%d not shown. Open the details.", len(u.Changes))
	case u.OutputsOnly:
		return "No resource changes"
	default:
		return noList
	}
}

// resourceList returns the changed resources in at most room bytes more than
// shortList, or shortList when there are none or when not one fits.
func (u *Unit) resourceList(room int) string {
	short := u.shortList()
	if len(u.Changes) == 0 {
		return short
	}

	var b strings.Builder

	b.WriteString(listOpen)

	reserve := len(listClose) + len(moreFormat) + len(strconv.Itoa(len(u.Changes)))

	for i := range u.Changes {
		line := "<br>" + kindWord(u.Changes[i].Kind) + " " + code(shorten(u.Changes[i].Address))
		if b.Len()+len(line)+reserve > room+len(short) {
			if i == 0 {
				return short
			}

			fmt.Fprintf(&b, moreFormat, len(u.Changes)-i)

			break
		}

		b.WriteString(line)
	}

	b.WriteString(listClose)

	return b.String()
}

// sentence returns s with a capital first letter. s is a text of this package.
func sentence(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// shorten cuts the middle of a long name or address, so that it does not take the
// room of others. The end stays, because it names the resource.
func shorten(s string) string {
	if len(s) <= halfShownText+halfShownText {
		return s
	}

	tail := len(s) - halfShownText
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}

	return cutText(s, halfShownText) + ellipsis + s[tail:]
}

// code returns s as code. A Git host makes no mention and no reference to an
// issue inside code. It still makes a link of a mail address, because it decodes
// the text first. The element around "@" stops that.
func code(s string) string {
	return "<code>" + strings.ReplaceAll(escape(s), "&#64;", "<span>&#64;</span>") + "</code>"
}

// escape returns s as text that is safe in Markdown, in a table cell and in an
// HTML attribute. Letters and digits of ASCII, the space, "/" and "-" stay. Each
// other ASCII character becomes a character reference, so that Markdown sees no
// markup and no web address. A hidden character and a byte that is not UTF-8
// become a visible escape, such as \u202e.
func escape(s string) string {
	var b strings.Builder

	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])

		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, "&#92;x%02x", s[i])
		case ident.HasHidden(string(r)):
			b.WriteString(strings.ReplaceAll(strings.Trim(strconv.QuoteRuneToASCII(r), "'"), `\`, "&#92;"))
		case plain(r):
			b.WriteRune(r)
		case r < utf8.RuneSelf:
			fmt.Fprintf(&b, "&#%d;", r)
		default:
			b.WriteString(html.EscapeString(string(r)))
		}

		i += size
	}

	return b.String()
}

// plain reports whether r is an ASCII character that has no meaning in Markdown.
func plain(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == ' ' || r == '/' || r == '-'
}
