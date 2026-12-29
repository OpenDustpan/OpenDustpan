package ident_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
)

// textError is an error with the text that a test gives.
type textError string

func (e textError) Error() string { return string(e) }

// TestBriefIsOneShortLine gives Brief a hostile text directly, with no other check.
func TestBriefIsOneShortLine(t *testing.T) {
	t.Parallel()

	hostile := textError("a\nlevel=ERROR\u001b[31m\u202E")
	if got := ident.Brief(hostile); got != "a?level=ERROR?[31m?" {
		t.Errorf("Brief = %q", got)
	}

	long := textError(strings.Repeat("é", 301))
	if got := ident.Brief(long); got != strings.Repeat("é", 300)+"... (cut)" {
		t.Errorf("Brief of a long text has %d bytes", len(got))
	}
}
