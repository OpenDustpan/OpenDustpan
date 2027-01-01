package job

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// uncovered is a profile port that finds no profile.
type uncovered struct{ asked bool }

func (p *uncovered) HasProfiles(context.Context, identity.Object) (bool, error) {
	p.asked = true
	return false, nil
}

func (*uncovered) CheckLocation(context.Context, identity.Object, Location) error { return nil }

func (*uncovered) FixProfiles(context.Context, identity.Object) ([]ProfilePin, error) {
	return nil, nil
}

// TestFixProfilesDropsForeignPins sends pins that the port did not make directly
// to the last layer, as if the check of the planned job failed.
func TestFixProfilesDropsForeignPins(t *testing.T) {
	t.Parallel()

	for _, executor := range []ExecutorKind{ExecutorRunner, ExecutorWriteBack} {
		var (
			req  StartRequest
			spec Spec
			unit identity.Object
		)

		spec.Executor, spec.Profiles = executor, make([]ProfilePin, 1)

		port := &uncovered{asked: false}
		if err := fixProfiles(t.Context(), port, unit, &req, &spec); err != nil || spec.Profiles != nil {
			t.Errorf("%s: pins = %+v, %v, want none", executor, spec.Profiles, err)
		}
		if port.asked != (executor == ExecutorRunner) {
			t.Errorf("%s: asked about profiles = %t, want only runner jobs to ask", executor, port.asked)
		}
	}
}
