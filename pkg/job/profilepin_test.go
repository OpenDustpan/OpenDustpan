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
		"no attachment":                func(p *job.ProfilePinParams) { p.Attachment = "" },
		"SQL in the attachment":        func(p *job.ProfilePinParams) { p.Attachment = "pat-1' OR 1=1" },
		"no authority":                 func(p *job.ProfilePinParams) { p.Authority = "" },
		"authority with a prefix only": func(p *job.ProfilePinParams) { p.Authority = "prn-" },
		"line end in an authority":     func(p *job.ProfilePinParams) { p.Authority = "prn-bo\r\nX: 1" },
		"long authority":               func(p *job.ProfilePinParams) { p.Authority = strings.Repeat("a", 65) },
		"no object":                    func(p *job.ProfilePinParams) { p.Object = identity.Object{} },
		"server object":                func(p *job.ProfilePinParams) { p.Object = identity.ServerObject() },
		"unit with no ID":              func(p *job.ProfilePinParams) { p.Object = unit },
		"unit with a bad ID":           func(p *job.ProfilePinParams) { p.Object = unit.WithUnitID("ws 1") },
		"collection with no ID": func(p *job.ProfilePinParams) {
			p.Object = identity.CollectionObject("acme", "team")
		},
		"no root":              func(p *job.ProfilePinParams) { p.Root.ID = "" },
		"root revision 0":      func(p *job.ProfilePinParams) { p.Root.Revision = 0 },
		"root with no name":    func(p *job.ProfilePinParams) { p.Root.Name = "" },
		"target revision -1":   func(p *job.ProfilePinParams) { p.Reads[0].Target.Revision = -1 },
		"hidden rune":          func(p *job.ProfilePinParams) { p.Reads[0].Target.Name = "a\u202eb" },
		"not UTF-8":            func(p *job.ProfilePinParams) { p.Reads[0].Reference = "a\xff" },
		"long reference":       func(p *job.ProfilePinParams) { p.Reads[0].Reference = strings.Repeat("a", 513) },
		"space at the end":     func(p *job.ProfilePinParams) { p.Reads[0].Reference = "aws " },
		"no reference":         func(p *job.ProfilePinParams) { p.Reads[0].Reference = "" },
		"authority is a name":  func(p *job.ProfilePinParams) { p.Authority = "admin" },
		"attachment is a name": func(p *job.ProfilePinParams) { p.Attachment = "base" },
		"root ID is a name":    func(p *job.ProfilePinParams) { p.Root.ID, p.Reads = "base", nil },
		"bad root ID":          func(p *job.ProfilePinParams) { p.Root.ID, p.Reads = "prf-1 x", nil },
		"bad target ID":        func(p *job.ProfilePinParams) { p.Reads[1].Target.ID = "prf-3' x" },
		"import of itself":     func(p *job.ProfilePinParams) { p.Reads[1].Target = p.Root },
		"imports apart from the root": func(p *job.ProfilePinParams) {
			p.Reads = append(p.Reads, readOf("prf-8", "x", revisionOf("prf-9", 1)), readOf("prf-9", "y", revisionOf("prf-8", 1)))
		},
		"import that vouches for itself": func(p *job.ProfilePinParams) {
			p.Reads = append(p.Reads, readOf("prf-9", "x", revisionOf("prf-9", 1)))
		},
		"read of a stranger": func(p *job.ProfilePinParams) { p.Reads[1].By = "prf-9" },
		"one import twice":   func(p *job.ProfilePinParams) { p.Reads = append(p.Reads, p.Reads[0]) },
		"too many imports": func(p *job.ProfilePinParams) {
			for i := range job.MaxProfileImports + 1 {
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

	at := func(attachment string, object identity.Object) job.ProfilePin {
		p := goodPin(t)
		p.Attachment, p.Object, p.Reads = attachment, object, nil

		return pinOf(t, p)
	}

	unit := first.Object
	inNamespace := at("pat-n", identity.NamespaceObject("acme"))
	inCollection := at("pat-c", identity.CollectionObject("acme", "team").WithCollectionID("col-1"))
	inUnit := at("pat-u", unit)

	renamed, err := identity.UnitObject("opentofu", "acme", "old-name")
	if err != nil {
		t.Fatal(err)
	}

	otherTool, err := identity.UnitObject("pulumi", "acme", "web/dev")
	if err != nil {
		t.Fatal(err)
	}

	// Two pins that are each under the limit of the imports.
	heavy := make([]job.ProfilePin, 0, 2)

	for _, id := range []string{"pat-1", "pat-2"} {
		p := goodPin(t)
		p.Attachment = id

		for i := range job.MaxProfileImports / 2 {
			p.Reads = append(p.Reads, readOf("prf-1", fmt.Sprintf("a-%d", i), revisionOf("prf-2", 1)))
		}

		heavy = append(heavy, pinOf(t, p))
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
		"the merge order":              {[]job.ProfilePin{inNamespace, inCollection, inUnit}, false},
		"the unit first":               {[]job.ProfilePin{inUnit, inNamespace}, true},
		"the collection first":         {[]job.ProfilePin{inCollection, inNamespace}, true},
		"the unit with its old name":   {[]job.ProfilePin{at("pat-1", renamed.WithUnitID("ws-1"))}, false},
		"another unit, same name":      {[]job.ProfilePin{at("pat-1", unit.WithUnitID("ws-2"))}, true},
		"another tool, same ID":        {[]job.ProfilePin{at("pat-1", otherTool.WithUnitID("ws-1"))}, true},
		"another namespace":            {[]job.ProfilePin{at("pat-1", identity.NamespaceObject("victim"))}, true},
		"a collection elsewhere": {[]job.ProfilePin{
			at("pat-1", identity.CollectionObject("victim", "team").WithCollectionID("col-1")),
		}, true},
		"too many imports in all":   {heavy, true},
		"a pin with no constructor": {make([]job.ProfilePin, 1), true},
	} {
		if checkErr := job.CheckProfilePins(unit, row.pins); errors.Is(checkErr, job.ErrInvalid) != row.bad {
			t.Errorf("%s: CheckProfilePins() = %v, want refused %v", name, checkErr, row.bad)
		}
	}
}

// TestProfilePinNamesACycle proves that the refusal of a cycle says so.
func TestProfilePinNamesACycle(t *testing.T) {
	t.Parallel()

	p := goodPin(t)
	p.Reads[1].Target = p.Root

	if _, err := job.NewProfilePin(p); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Errorf("NewProfilePin() = %v, want the cycle in the text", err)
	}
}
