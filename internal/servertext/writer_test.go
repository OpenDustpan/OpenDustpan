package servertext_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/servertext"
)

// TestWriterRemovesASplitCredential prints a credential in two writes, and
// checks that each complete line goes out at once.
func TestWriterRemovesASplitCredential(t *testing.T) {
	t.Parallel()

	var out strings.Builder

	w := servertext.NewWriter(&out, servertext.New(fakeToken))

	for _, step := range []struct{ text, want string }{
		{"one\ntwo " + fakeToken[:5], "one\n"},
		{fakeToken[5:] + "\n", "one\ntwo " + servertext.Removed + "\n"},
		{"end", "one\ntwo " + servertext.Removed + "\n"},
	} {
		if n, err := fmt.Fprint(w, step.text); err != nil || n != len(step.text) {
			t.Fatalf("write = %d, %v", n, err)
		}

		if out.String() != step.want {
			t.Errorf("output = %q, want %q", out.String(), step.want)
		}
	}

	if err := w.Flush(); err != nil || !strings.HasSuffix(out.String(), "\nend") {
		t.Errorf("output after the flush = %q, %v", out.String(), err)
	}
}

var errClosed = errors.New("closed")

type closedWriter struct{}

func (closedWriter) Write([]byte) (int, error) { return 0, errClosed }

func TestWriterReportsAFailedWrite(t *testing.T) {
	t.Parallel()

	w := servertext.NewWriter(closedWriter{}, servertext.New())
	if _, err := fmt.Fprintln(w, "line"); !errors.Is(err, errClosed) {
		t.Errorf("Write = %v, want errClosed", err)
	}
}
