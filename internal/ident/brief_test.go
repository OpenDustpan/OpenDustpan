package ident_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
)

// TestBriefIsOneShortLine gives Brief a hostile text directly, with no other check.
func TestBriefIsOneShortLine(t *testing.T) {
	t.Parallel()

	//nolint:err113 // The text is the input of the test.
	hostile := errors.New("a\nlevel=ERROR\u001b[31m\u202E")
	if got := ident.Brief(hostile); got != "a?level=ERROR?[31m?" {
		t.Errorf("Brief = %q", got)
	}

	//nolint:err113 // The text is the input of the test.
	long := errors.New(strings.Repeat("é", 301))
	if got := ident.Brief(long); got != strings.Repeat("é", 300)+"... (cut)" {
		t.Errorf("Brief of a long text has %d bytes", len(got))
	}
}
