package execution

import (
	"errors"
	"strings"
	"testing"
)

// TestBriefIsOneShortLine gives brief a hostile text directly, with no other check.
func TestBriefIsOneShortLine(t *testing.T) {
	t.Parallel()

	//nolint:err113 // The text is the input of the test.
	hostile := errors.New("a\nlevel=ERROR\u001b[31m\u202E")
	if got := brief(hostile); got != "a?level=ERROR?[31m?" {
		t.Errorf("brief = %q", got)
	}

	//nolint:err113 // The text is the input of the test.
	long := errors.New(strings.Repeat("é", maxDetail+1))
	if got := brief(long); got != strings.Repeat("é", maxDetail)+"... (cut)" {
		t.Errorf("brief of a long text has %d bytes", len(got))
	}
}
