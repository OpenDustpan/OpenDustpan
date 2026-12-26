package writebacksvc

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
)

const (
	// listedKeys is the most keys of one file that a commit message names.
	listedKeys = 20
	// maxTitleBytes keeps the title of the commit below the limit of a title of
	// a review request.
	maxTitleBytes = 200
	// maxNameRunes is the longest display name that a commit message has.
	maxNameRunes = 100
	// maxPersonBytes is the longest name or address of the Co-authored-by line.
	maxPersonBytes = 255
	// maxSummaryBytes is the size at which the list of the files and the keys
	// stops. It keeps the message below forge.MaxMessageBytes.
	maxSummaryBytes = 32 << 10
)

// A Git host acts on some texts, for example "closes #12", "@org/team", "GH-12"
// or a URL. So a text from outside goes into a message only when it matches one
// of these patterns and has no actingText. The server leaves out each other
// text, and never changes it.
var (
	// unitText is for the name of a unit and for a path.
	unitText    = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	keyText     = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)
	addressText = regexp.MustCompile(`^[A-Za-z0-9._+-]+@[A-Za-z0-9.-]+$`)
	actingText  = regexp.MustCompile(`(?i)gh-\d|www\.`)
)

func plain(pattern *regexp.Regexp, text string) bool {
	return pattern.MatchString(text) && !actingText.MatchString(text)
}

// plainName reports whether a display name can be in a message. It has letters,
// marks, digits, spaces and a few signs that no Git host acts on. It has no line
// break and no angle bracket, so a name never adds a second trailer. It does not
// start or end with a space, because a Git host refuses such an author.
func plainName(name string) bool {
	if utf8.RuneCountInString(name) > maxNameRunes || len(name) > maxPersonBytes || strings.TrimSpace(name) != name ||
		actingText.MatchString(name) {
		return false
	}

	allowed := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || strings.ContainsRune(" .-_'(),", r)
	}

	return strings.ContainsFunc(name, unicode.IsLetter) &&
		!strings.ContainsFunc(name, func(r rune) bool { return !allowed(r) })
}

// message returns the text of the commit, with the trailer in the last
// paragraph.
func message(spec *job.Spec, e *edits, s Starter, trailer string) string {
	return title(spec) + "\n\n" + startedBy(s) + summary(e) + "\n" + trailer
}

// title returns one line that names the unit, or only its kind for a name that
// a message cannot have.
func title(spec *job.Spec) string {
	name := spec.Unit.UnitName()

	switch {
	case plain(unitText, name):
	case spec.Unit.Tool() == "pulumi":
		name = "a stack"
	default:
		name = "a workspace"
	}

	t := "Change the config of " + name

	// The allowlist has only characters of one byte.
	return t[:min(len(t), maxTitleBytes)]
}

// summary lists the files and the keys, and no value. Each line starts with four
// spaces, so that the Git host shows it as text. A path or a key that a message
// cannot have is only counted.
func summary(e *edits) string {
	var (
		b      strings.Builder
		others int
	)

	for _, f := range e.files {
		if !plain(unitText, f.path) || b.Len() >= maxSummaryBytes {
			others++

			continue
		}

		fmt.Fprintf(&b, "    %q\n", f.path)

		listed := 0

		for _, k := range slices.Sorted(maps.Keys(f.keys)) {
			if listed < listedKeys && b.Len() < maxSummaryBytes && plain(keyText, k) {
				fmt.Fprintf(&b, "      %q\n", k)

				listed++
			}
		}

		b.WriteString(counted("      ", len(f.keys)-listed, "key"))
	}

	b.WriteString(counted("    ", others, "file"))

	return b.String()
}

// counted returns a line with the number of the names that the text leaves out,
// or an empty string for none.
func counted(indent string, n int, what string) string {
	switch n {
	case 0:
		return ""
	case 1:
		return indent + "1 other " + what + "\n"
	default:
		return fmt.Sprintf("%s%d other %ss\n", indent, n, what)
	}
}

// author returns the person for the Co-authored-by line. The line needs a name
// and an address, and the commit does not need the line. So the zero Person,
// which makes no line, is the answer for a name or an address that could break
// it.
func author(s Starter) forge.Person {
	if !plainName(s.Name) || len(s.Address) > maxPersonBytes || !addressText.MatchString(s.Address) {
		return forge.Person{Name: "", Email: ""}
	}

	return forge.Person{Name: s.Name, Email: s.Address}
}

// startedBy returns the line for a starter with no Co-authored-by line, or an
// empty string.
func startedBy(s Starter) string {
	if !plainName(s.Name) || author(s) != (forge.Person{Name: "", Email: ""}) {
		return ""
	}

	return fmt.Sprintf("Started by %s.\n\n", s.Name)
}
