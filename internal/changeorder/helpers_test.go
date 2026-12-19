package changeorder_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const acme namespace.Name = "acme"

// t0 is the time of the create in each test.
func t0() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) }

func person(id, subject string) changeorder.Actor {
	return changeorder.Actor{PrincipalID: id, Subject: subject, Kind: identity.KindPerson, Agent: ""}
}

// alice is the creator in each test.
func alice() changeorder.Actor { return person("prn-alice", "alice") }

func unit(t *testing.T, ns namespace.Name, name, id string) identity.Object {
	t.Helper()

	o, err := identity.UnitObject("pulumi", ns, name)
	if err != nil {
		t.Fatalf("UnitObject(%q): %v", name, err)
	}

	return o.WithUnitID(id)
}

func units(t *testing.T, n int) []identity.Object {
	t.Helper()

	out := make([]identity.Object, 0, n)
	for i := range n {
		out = append(out, unit(t, acme, fmt.Sprintf("u%d", i), fmt.Sprintf("unit-%d", i)))
	}

	return out
}

func newOrder(t *testing.T) changeorder.Order {
	t.Helper()

	o, err := changeorder.NewOrder(changeorder.Input{
		Namespace:   acme,
		Title:       "Rotate keys",
		Description: "Rotate the keys of two stacks.",
		Creator:     alice(),
		Units:       units(t, 2),
	}, t0())
	if err != nil {
		t.Fatalf("NewOrder: %v", err)
	}

	return o
}

func wantErr(t *testing.T, err, want error, mention string) {
	t.Helper()

	if err == nil {
		t.Fatalf("error = nil, want %v", want)
	}

	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}

	if mention != "" && !strings.Contains(err.Error(), mention) {
		t.Fatalf("error %q does not name %q", err, mention)
	}
}

func errorsIs(err, target error) bool {
	return errors.Is(err, target)
}
