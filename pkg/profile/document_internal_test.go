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

	want := newDigests(false).of(head.Content[0])

	if err = checkWritten([]byte("# c\n'a': \"x\"\nb: null\n"), want); err != nil {
		t.Errorf("the same document in another form: %v", err)
	}

	for _, text := range []string{"a: y\nb: ~\n", "a: x\nb: ''\n", "b: ~\na: x\n", "a: x\n", "a: [x\n", ""} {
		if err = checkWritten([]byte(text), want); !errors.Is(err, ErrInvalid) {
			t.Errorf("checkWritten(%q) = %v, want ErrInvalid", text, err)
		}
	}
}
