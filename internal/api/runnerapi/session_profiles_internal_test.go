package runnerapi

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// errDriver is an error that no rule of a profile makes.
var errDriver = errors.New("driver detail")

// TestClassifyProfileHidesUnknownText proves that a refusal with a cause that is
// no rule answers a fixed text.
func TestClassifyProfileHidesUnknownText(t *testing.T) {
	t.Parallel()

	_, body, ok := classifyProfile(fmt.Errorf("%w: %w", errProfileRefused, errDriver))
	if !ok || strings.Contains(body.Message, errDriver.Error()) {
		t.Errorf("answer = %+v, %t, want a refusal with no text of the cause", body, ok)
	}
}

// TestClassifyProfileNamesTheRule proves that a refusal by a rule tells which one.
func TestClassifyProfileNamesTheRule(t *testing.T) {
	t.Parallel()

	for _, rule := range append(profileRefusals(), job.ErrSecretsWithheld, job.ErrGateEnforced) {
		_, body, ok := classifyProfile(fmt.Errorf("%w: attachment pat-1: %w", errProfileRefused, rule))
		if !ok || !strings.Contains(body.Message, "attachment pat-1: "+rule.Error()) {
			t.Errorf("answer = %+v, %t, want the text of %v", body, ok, rule)
		}
	}
}
