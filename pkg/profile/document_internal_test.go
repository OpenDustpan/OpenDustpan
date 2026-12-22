package profile

import (
	"errors"
	"testing"
)

// TestCheckWritten gives the last check a text with another value, as if the
// encoder had changed it.
func TestCheckWritten(t *testing.T) {
	t.Parallel()

	head, err := decodeHead([]byte("a: x\nb: ~\n"))
	if err != nil {
		t.Fatalf("decodeHead: %v", err)
	}

	want := nodeText(head.Content[0])

	if err = checkWritten([]byte("# c\n'a': \"x\"\nb: null\n"), want); err != nil {
		t.Errorf("the same document in another form: %v", err)
	}

	for _, text := range []string{"a: y\nb: ~\n", "a: x\nb: ''\n", "b: ~\na: x\n", "a: x\n", "a: [x\n", ""} {
		if err = checkWritten([]byte(text), want); !errors.Is(err, ErrInvalid) {
			t.Errorf("checkWritten(%q) = %v, want ErrInvalid", text, err)
		}
	}
}

// TestNodeTextTellsNodesApart gives pairs of texts that look the same when a tag is
// not quoted, or when each null counts as empty.
func TestNodeTextTellsNodesApart(t *testing.T) {
	t.Parallel()

	text := func(source string) string {
		head, err := decodeHead([]byte(source))
		if err != nil {
			t.Fatalf("decodeHead(%q): %v", source, err)
		}

		return nodeText(head.Content[0])
	}

	const forged = "a: !<%21%21map%22%20%22%22%202%0A8%20%22%21%21str%22%20%22h%22%200%0A8%20%22%21%21str> x\n"

	for _, pair := range [][2]string{
		{"a: !!null evil\n", "a: null\n"},
		{"a: !!null 'x'\n", "a: !!null 'y'\n"},
		{forged, "a: { h: x }\n"},
		{"a: !<x%0Ay> z\n", "a: !<x> z\n"},
		{"a: '1'\n", "a: 1\n"},
	} {
		if text(pair[0]) == text(pair[1]) {
			t.Errorf("%q and %q have one text", pair[0], pair[1])
		}
	}

	if want := "4 \"!!map\" \"\" 2\n8 \"!!str\" \"a\" 0\n8 \"!x\\ny\" \"z\" 0\n"; text("a: !<%21x%0Ay> z\n") != want {
		t.Errorf("text = %q, want one line for each node: %q", text("a: !<%21x%0Ay> z\n"), want)
	}

	if text("a: ~\nb: null\nc:\n") != text("a: null\nb:\nc: NULL\n") {
		t.Error("two forms of a null are not the same")
	}
}
