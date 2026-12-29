package gatetest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
)

// RunProducer checks the producer p of facts against the port gate.Producer. known is
// a change whose first unit has facts that are not zero, and unknown is a change whose
// first unit has facts that p cannot give.
func RunProducer(t *testing.T, p gate.Producer, known, unknown gate.Change) {
	t.Helper()

	t.Run("fills only its group", func(t *testing.T) {
		t.Parallel()
		producerFillsItsGroup(t, p, known)
	})

	t.Run("an unknown fact is an error and no value", func(t *testing.T) {
		t.Parallel()

		var got, zero gate.Facts
		if err := p.Produce(t.Context(), unknown, 0, &got); err == nil {
			t.Fatalf("Produce() = nil with %+v, want an error", got)
		}

		if !reflect.DeepEqual(got, zero) {
			t.Errorf("facts = %+v, want no value with an error", got)
		}
	})

	t.Run("a unit outside the change is an error", func(t *testing.T) {
		t.Parallel()

		for _, unit := range []int{-1, len(known.Units)} {
			var got gate.Facts
			if err := p.Produce(t.Context(), known, unit, &got); err == nil {
				t.Errorf("Produce(unit %d) = nil, want an error", unit)
			}
		}
	})

	t.Run("ends with the context", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		var got gate.Facts
		if err := p.Produce(ctx, known, 0, &got); !errors.Is(err, context.Canceled) {
			t.Errorf("Produce() = %v, want context.Canceled", err)
		}
	})
}

// producerFillsItsGroup checks that p changes its own group for known, and no other.
func producerFillsItsGroup(t *testing.T, p gate.Producer, known gate.Change) {
	t.Helper()

	var got, zero gate.Facts
	if err := p.Produce(t.Context(), known, 0, &got); err != nil {
		t.Fatalf("Produce() = %v, want facts", err)
	}

	groups, empty := factGroups(t, &got), factGroups(t, &zero)
	for name := range groups {
		own := name == string(p.Group())
		if changed := !reflect.DeepEqual(groups[name], empty[name]); changed != own {
			t.Errorf("group %s: changed = %t, want %t: %v", name, changed, own, groups[name])
		}
	}

	if !p.Group().HasAvailable() {
		return
	}

	own, ok := groups[string(p.Group())].(map[string]any)
	if available, isBool := own["available"].(bool); !ok || !isBool || !available {
		t.Errorf("group %s = %v, want available true", p.Group(), own)
	}
}

// factGroups returns the JSON form of f by group.
func factGroups(t *testing.T, f *gate.Facts) map[string]any {
	t.Helper()

	f.Schema = gate.SchemaVersion{Subject: string(gate.PointChangePlanned), Major: 1, Minor: 0}

	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}

	var out map[string]any
	if err = json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}

	return out
}
