package job_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

func revisionOf(id string, number int) job.ProfileRevision {
	return job.ProfileRevision{ID: id, Name: "team/" + id, Revision: number}
}

func readOf(by, reference string, target job.ProfileRevision) job.ProfilePinRead {
	return job.ProfilePinRead{By: by, Reference: reference, Target: target}
}

// goodPin is a pin of a unit: prf-1 imports prf-2, and prf-2 imports prf-3.
func goodPin(t *testing.T) job.ProfilePinParams {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	return job.ProfilePinParams{
		Attachment: "pat-1", Authority: "prn-bo", Object: unit.WithUnitID("ws-1"), Root: revisionOf("prf-1", 3),
		Reads: []job.ProfilePinRead{
			readOf("prf-1", "team/prf-2@stable", revisionOf("prf-2", 1)),
			readOf("prf-2", "team/prf-3", revisionOf("prf-3", 8)),
		},
	}
}

func pinOf(t *testing.T, p job.ProfilePinParams) job.ProfilePin {
	t.Helper()

	pin, err := job.NewProfilePin(p)
	if err != nil {
		t.Fatal(err)
	}

	return pin
}

func TestProfilePinKeepsItsParts(t *testing.T) {
	t.Parallel()

	in := goodPin(t)
	pin := pinOf(t, in)

	// A later change of the input or of an answer does not change the pin.
	in.Reads[0].Target.Revision = 99
	pin.Params().Reads[0].Target.Revision = 99

	if got := pin.Params(); !reflect.DeepEqual(got, goodPin(t)) {
		t.Errorf("Params() = %+v, want the parts of the pin", got)
	}

	want := []job.ProfileRevision{revisionOf("prf-1", 3), revisionOf("prf-2", 1), revisionOf("prf-3", 8)}
	if got := pin.Revisions(); !reflect.DeepEqual(got, want) {
		t.Errorf("Revisions() = %+v, want %+v", got, want)
	}

	for _, obj := range []identity.Object{
		identity.NamespaceObject("acme"), identity.CollectionObject("acme", "team").WithCollectionID("col-1"),
	} {
		in = goodPin(t)
		in.Object = obj
		pinOf(t, in)
	}
}

func TestProfilePinHostile(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	for name, change := range map[string]func(p *job.ProfilePinParams){
		"no attachment":            func(p *job.ProfilePinParams) { p.Attachment = "" },
		"SQL in the attachment":    func(p *job.ProfilePinParams) { p.Attachment = "pat-1' OR 1=1" },
		"no authority":             func(p *job.ProfilePinParams) { p.Authority = "" },
		"line end in an authority": func(p *job.ProfilePinParams) { p.Authority = "prn-bo\r\nX: 1" },
		"long authority":           func(p *job.ProfilePinParams) { p.Authority = strings.Repeat("a", 65) },
		"no object":                func(p *job.ProfilePinParams) { p.Object = identity.Object{} },
		"server object":            func(p *job.ProfilePinParams) { p.Object = identity.ServerObject() },
		"unit with no ID":          func(p *job.ProfilePinParams) { p.Object = unit },
		"unit with a bad ID":       func(p *job.ProfilePinParams) { p.Object = unit.WithUnitID("ws 1") },
		"collection with no ID": func(p *job.ProfilePinParams) {
			p.Object = identity.CollectionObject("acme", "team")
		},
		"no root":            func(p *job.ProfilePinParams) { p.Root.ID = "" },
		"root revision 0":    func(p *job.ProfilePinParams) { p.Root.Revision = 0 },
		"root with no name":  func(p *job.ProfilePinParams) { p.Root.Name = "" },
		"target revision -1": func(p *job.ProfilePinParams) { p.Reads[0].Target.Revision = -1 },
		"hidden rune":        func(p *job.ProfilePinParams) { p.Reads[0].Target.Name = "a\u202eb" },
		"not UTF-8":          func(p *job.ProfilePinParams) { p.Reads[0].Reference = "a\xff" },
		"long reference":     func(p *job.ProfilePinParams) { p.Reads[0].Reference = strings.Repeat("a", 513) },
		"space at the end":   func(p *job.ProfilePinParams) { p.Reads[0].Reference = "aws " },
		"no reference":       func(p *job.ProfilePinParams) { p.Reads[0].Reference = "" },
		"read of a stranger": func(p *job.ProfilePinParams) { p.Reads[1].By = "prf-9" },
		"one import twice":   func(p *job.ProfilePinParams) { p.Reads = append(p.Reads, p.Reads[0]) },
		"too many imports": func(p *job.ProfilePinParams) {
			for i := range 32*job.MaxProfileRevisions + 1 {
				p.Reads = append(p.Reads, readOf("prf-1", fmt.Sprintf("a-%d", i), revisionOf("prf-2", 1)))
			}
		},
	} {
		p := goodPin(t)
		change(&p)

		if _, pinErr := job.NewProfilePin(p); !errors.Is(pinErr, job.ErrInvalid) {
			t.Errorf("%s: NewProfilePin() = %v, want ErrInvalid", name, pinErr)
		}
	}
}

func TestCheckProfilePins(t *testing.T) {
	t.Parallel()

	first := goodPin(t)

	other := goodPin(t)
	other.Attachment = "pat-2"

	moved := goodPin(t)
	moved.Attachment = "pat-2"
	moved.Reads[0].Target.Revision = 2

	wide := goodPin(t)
	for i := range job.MaxProfileRevisions {
		wide.Reads = append(
			wide.Reads,
			readOf("prf-1", fmt.Sprintf("a-%d", i), revisionOf(fmt.Sprintf("prf-w%d", i), 1)),
		)
	}

	many := make([]job.ProfilePin, 0, job.MaxProfilePins+1)

	for i := range job.MaxProfilePins + 1 {
		p := goodPin(t)
		p.Attachment = fmt.Sprintf("pat-%d", i)
		many = append(many, pinOf(t, p))
	}

	for name, row := range map[string]struct {
		pins []job.ProfilePin
		bad  bool
	}{
		"none":                         {nil, false},
		"two attachments":              {[]job.ProfilePin{pinOf(t, first), pinOf(t, other)}, false},
		"the limit":                    {many[:job.MaxProfilePins], false},
		"above the limit":              {many, true},
		"one attachment twice":         {[]job.ProfilePin{pinOf(t, first), pinOf(t, first)}, true},
		"an import with two revisions": {[]job.ProfilePin{pinOf(t, first), pinOf(t, moved)}, true},
		"too many revisions":           {[]job.ProfilePin{pinOf(t, wide)}, true},
		"a pin with no constructor":    {make([]job.ProfilePin, 1), true},
	} {
		if err := job.CheckProfilePins(row.pins); errors.Is(err, job.ErrInvalid) != row.bad {
			t.Errorf("%s: CheckProfilePins() = %v, want refused %v", name, err, row.bad)
		}
	}
}
