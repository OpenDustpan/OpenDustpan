package provider_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/profile/provider"
)

// unitOf returns one source unit.
func unitOf(t *testing.T, name string) provider.SourceUnit {
	t.Helper()

	o, err := identity.UnitObject("opentofu", "acme", name)
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	return provider.SourceUnit{Key: name, Unit: o.WithUnitID("id-" + name)}
}

// jobOrigin returns the origin of an open by a job.
func jobOrigin(t *testing.T, block, unit string) provider.Origin {
	t.Helper()

	o := noOrigin()
	o.Claim = durable.Claim{Operation: "op-1", Owner: "runner-1", Token: 3, ExpiresAt: clock()}
	o.Attachment = outputshare.AttachmentRef{Attachment: "att-1", Profile: "prof-1", Block: block, Revision: 2}
	o.RefProtected = true
	o.Units = []provider.SourceUnit{unitOf(t, unit)}

	return o
}

// directOrigin returns the origin of a direct open.
func directOrigin(t *testing.T) provider.Origin {
	t.Helper()

	o := noOrigin()
	o.Principal.Subject = "dana"
	o.Units = []provider.SourceUnit{unitOf(t, "network")}

	return o
}

// TestRunOrigin checks that each adapter gets the origin of its own block, that a
// change by one adapter reaches nobody, and that an input with the name of a field of
// Origin does not change it.
func TestRunOrigin(t *testing.T) {
	t.Parallel()

	var got []provider.Origin

	adapter := newDynamic(nil, []provider.Output{plain("v")}, nil)
	adapter.spec.Inputs = append(adapter.spec.Inputs, field("RefProtected", provider.TypeBoolean, false, false),
		field("Units", provider.TypeList, false, false))
	adapter.open = func(_ context.Context, r provider.Request) (provider.Result, error) {
		seen := r.Origin
		seen.Units = append([]provider.SourceUnit(nil), r.Origin.Units...)
		got = append(got, seen)
		r.Origin.Units[0].Key = "changed"

		return provider.Result{
			Value: provider.Value{"v": {Value: "x", Secret: false}}, Expires: time.Time{}, Identity: "",
		}, nil
	}

	a, b, c := outputsBlock("a"), outputsBlock("BlockB"), outputsBlock("c")
	a.Origin = jobOrigin(t, "a", "network")
	b.Origin = jobOrigin(t, "BlockB", "db")
	b.Origin.RefProtected = false
	b.Inputs["RefProtected"] = provider.Leaf{Value: true, Secret: false}
	b.Inputs["Units"] = provider.Leaf{Value: []any{"network"}, Secret: false}
	c.Origin = directOrigin(t)

	if _, err := registry(t, adapter).Run(t.Context(), []provider.Block{a, b, c}, noCall()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	wantB := jobOrigin(t, "BlockB", "db")
	wantB.RefProtected = false

	want := []provider.Origin{jobOrigin(t, "a", "network"), wantB, directOrigin(t)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the adapters got the origins %+v, want %+v", got, want)
	}

	if a.Origin.Units[0].Key != "network" {
		t.Error("an adapter changed the origin of the caller")
	}
}

// TestRunRefusesABadOrigin sends an origin that is of no job and of no principal, or of
// both, or that belongs to another block. No adapter opens.
func TestRunRefusesABadOrigin(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		mod    func(o *provider.Origin)
		name   string
		direct bool
	}{
		{func(o *provider.Origin) { o.Principal.Subject = "dana" }, "a job and a principal", false},
		{func(o *provider.Origin) { o.Principal.Admin = true }, "a job and an administrator with no name", false},
		{func(o *provider.Origin) { o.Claim.Operation = "" }, "a claim with no operation", false},
		{func(o *provider.Origin) { o.Claim.Token = 0 }, "a claim with no token", false},
		{func(o *provider.Origin) { o.Claim = noOrigin().Claim }, "an attachment with no claim", false},
		{func(o *provider.Origin) { o.Attachment = noOrigin().Attachment }, "a claim with no attachment", false},
		{func(o *provider.Origin) { o.Attachment.Revision = 0 }, "an attachment that is not valid", false},
		{func(o *provider.Origin) { o.Attachment.Block = "b" }, "an attachment of another block", false},
		{func(o *provider.Origin) { o.Principal = noOrigin().Principal }, "units for nobody", true},
		{func(o *provider.Origin) { o.Principal.Subject, o.Principal.Admin = "", true }, "no subject", true},
		{func(o *provider.Origin) { o.Units[0].Key = "" }, "a unit with no key", false},
		{func(o *provider.Origin) { o.Units = append(o.Units, o.Units[0]) }, "a key that repeats", false},
		{func(o *provider.Origin) { o.Units[0].Unit = o.Units[0].Unit.WithUnitID("") }, "a unit with no ID", true},
		{func(o *provider.Origin) { o.Units[0].Unit = identity.CallerObject() }, "an object that is no unit", true},
		{func(o *provider.Origin) { o.RefProtected = true }, "a direct open with a ref", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			log := &calls{list: nil, mu: sync.Mutex{}}
			reg := registry(t, newDynamic(log, []provider.Output{plain("v")}, nil))

			b := outputsBlock("a")
			b.Origin = jobOrigin(t, "a", "network")

			if tc.direct {
				b.Origin = directOrigin(t)
			}

			tc.mod(&b.Origin)

			_, err := reg.Run(t.Context(), []provider.Block{b}, noCall())
			if !errors.Is(err, profile.ErrInvalid) {
				t.Errorf("Run = %v, want profile.ErrInvalid", err)
			}

			if len(log.get()) != 0 {
				t.Errorf("calls = %v, want none", log.get())
			}
		})
	}
}
