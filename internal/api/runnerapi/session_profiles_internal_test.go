package runnerapi

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestClassifyProfileHidesUnknownText proves that a refusal with a cause that is
// no rule answers a fixed text.
func TestClassifyProfileHidesUnknownText(t *testing.T) {
	t.Parallel()

	cause := errors.New("driver detail")

	_, body, ok := classifyProfile(fmt.Errorf("%w: %w", errProfileRefused, cause))
	if !ok || strings.Contains(body.Message, cause.Error()) {
		t.Errorf("answer = %+v, %t, want a refusal with no text of the cause", body, ok)
	}
}
