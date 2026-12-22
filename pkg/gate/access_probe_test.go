package gate_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestProbeOfALimitWritesNoRecord proves that a question that refuses nothing,
// for example the filter of a list, gets the answer of the limits and leaves no
// decision record, and that the refusal of a call leaves one.
func TestProbeOfALimitWritesNoRecord(t *testing.T) {
	t.Parallel()

	e := newSWEnv(t, swUnits{collections: nil, labels: nil}, nil)
	e.putScopeLimit(t, gate.NamespaceScope("acme"), forbidServiceCalls)

	limited := gate.LimitedAuthorizer(grants{allow: map[string]bool{"ci": true}}, e.svc)
	ci, action, obj := principal("ci", false), identity.ActionNamespaceRead, identity.NamespaceObject("acme")

	for name, err := range map[string]error{
		"identity.Probe":   identity.Probe(t.Context(), limited, ci, action, obj),
		"gate.ProbeLimits": gate.ProbeLimits(t.Context(), limited, ci, action, obj),
		"ProbeLimits":      e.svc.ProbeLimits(t.Context(), ci, action, obj),
	} {
		refusal, ok := errors.AsType[*gate.RefusalError](err)
		if !ok || !errors.Is(err, identity.ErrDenied) || !errors.Is(err, gate.ErrLimited) {
			t.Fatalf("%s = %v, want a refusal of the limit", name, err)
		}

		if refusal.Record != "" {
			t.Errorf("%s wrote the record %s, want none", name, refusal.Record)
		}
	}

	refusal, ok := errors.AsType[*gate.RefusalError](gate.CheckLimits(t.Context(), limited, ci, action, obj))
	if !ok {
		t.Fatal("CheckLimits allows a call under a limit")
	}

	// A probe before it would have opened the record, and this call would count 2.
	rec, err := e.store.Records().Get(t.Context(), "acme", refusal.Record)
	if err != nil || rec.Count != 1 {
		t.Fatalf("the record of the first refused call counts %d, %v, want 1", rec.Count, err)
	}

	if err := gate.ProbeLimits(t.Context(), grants{allow: map[string]bool{"ci": true}}, ci, action, obj); err != nil {
		t.Errorf("ProbeLimits of an authorizer with no limits = %v, want nil", err)
	}
}
