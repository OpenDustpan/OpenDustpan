package textdiff_test

import (
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/textdiff"
)

func render(lines []textdiff.Line) string {
	var sb strings.Builder
	for _, l := range lines {
		sb.WriteByte(byte(l.Op))
		sb.WriteString(l.Text)
		sb.WriteByte('|')
	}

	return sb.String()
}

func TestLines(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		a, b string
		want string
	}{
		{"equal", "a\nb\n", "a\nb\n", " a| b|"},
		{"both empty", "", "", ""},
		{"added to empty", "", "a\n", "+a|"},
		{"removed to empty", "a\n", "", "-a|"},
		{"one line changed", "a\nb\nc\n", "a\nx\nc\n", " a|-b|+x| c|"},
		{"a line added in the middle", "a\nc\n", "a\nb\nc\n", " a|+b| c|"},
		{"a line removed at the start", "a\nb\n", "b\n", "-a| b|"},
		{"no line end at the end", "a\nb", "a\nb\n", " a| b|"},
		{"all different", "a\nb\n", "c\nd\n", "-a|-b|+c|+d|"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := render(textdiff.Lines(tc.a, tc.b)); got != tc.want {
				t.Errorf("Lines(%q, %q) = %q, want %q", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

// TestLinesRebuildsBothTexts checks, on longer texts, that the kept and
// removed lines give the old text and the kept and added lines the new one.
func TestLinesRebuildsBothTexts(t *testing.T) {
	t.Parallel()

	a := strings.Repeat("x\ny\nz\n", 50) + "end\n"
	b := strings.Repeat("x\nq\nz\nw\n", 40) + "end\n"

	var old, nw strings.Builder

	for _, l := range textdiff.Lines(a, b) {
		if l.Op != textdiff.Add {
			old.WriteString(l.Text + "\n")
		}

		if l.Op != textdiff.Remove {
			nw.WriteString(l.Text + "\n")
		}
	}

	if old.String() != a || nw.String() != b {
		t.Error("the lines of the diff do not rebuild both texts")
	}
}

// TestLinesBounded sends two texts with more edits than the limit: the diff
// answers each old line removed and each new line added.
func TestLinesBounded(t *testing.T) {
	t.Parallel()

	var a, b strings.Builder
	for i := range textdiff.MaxEdits {
		a.WriteString("a" + strings.Repeat("x", i%7) + "\n")
		b.WriteString("b" + strings.Repeat("y", i%5) + "\n")
	}

	lines := textdiff.Lines(a.String(), b.String())
	if len(lines) != 2*textdiff.MaxEdits || lines[0].Op != textdiff.Remove ||
		lines[len(lines)-1].Op != textdiff.Add {
		t.Errorf("bounded diff has %d lines, want %d removed then added", len(lines), 2*textdiff.MaxEdits)
	}
}

// TestLinesBoundedKeepsNoLine proves the bound alone: each other line is in
// both texts, so the shortest script keeps them, but it has more than
// MaxEdits edits, so Lines answers each old line removed and each new line
// added, with no kept line.
func TestLinesBoundedKeepsNoLine(t *testing.T) {
	t.Parallel()

	var a, b strings.Builder

	pairs := textdiff.MaxEdits/2 + 1
	for i := range pairs {
		a.WriteString("same\nold" + strconv.Itoa(i) + "\n")
		b.WriteString("same\nnew" + strconv.Itoa(i) + "\n")
	}

	lines := textdiff.Lines(a.String(), b.String())
	if len(lines) != 4*pairs {
		t.Fatalf("bounded diff has %d lines, want %d", len(lines), 4*pairs)
	}

	for i, l := range lines {
		if l.Op == textdiff.Keep {
			t.Fatalf("line %d is kept, want no kept line above the bound", i)
		}
	}
}

func TestUnified(t *testing.T) {
	t.Parallel()

	if got := textdiff.Unified("a\nb\n", "a\nb\n"); got != "" {
		t.Errorf("Unified of equal texts = %q, want empty", got)
	}

	if got := textdiff.Unified("a\nb\n", "a\nc\n"); got != " a\n-b\n+c\n" {
		t.Errorf("Unified = %q", got)
	}
}
