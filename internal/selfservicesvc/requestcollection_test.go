package selfservicesvc_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/selfservicesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestRequestsSubmitChecksCollection proves that a create needs the action on the
// collection of the blueprint, and that the entry names the collection.
func TestRequestsSubmitChecksCollection(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	if _, err := p.runSubmit(t, person(), submitOf(document("3"))); err != nil {
		t.Fatal(err)
	}

	last := p.asked[len(p.asked)-1]
	if last.action != identity.ActionCollectionCreateUnit || last.principal.Subject != "alice" ||
		last.object.Kind != selfservice.ObjectCollection || last.object.Unit.CollectionName() != "databases" ||
		last.object.Unit.CollectionID() != collectionID || last.object.Namespace != "payments" {
		t.Errorf("last check = %+v, want collection:create-unit on the collection", last)
	}

	if len(p.submitted) != 1 {
		t.Fatalf("%d writes, want 1", len(p.submitted))
	}

	checkCollectionEntry(t, &p.submitted[0].Audit[0])
}

func checkCollectionEntry(t *testing.T, e *audit.Entry) {
	t.Helper()

	changes := audit.EncodeChanges(e.Changes)
	for _, want := range []string{
		`"key":"collection-id","new":"col-databases"`, `"key":"collection","new":"databases"`,
	} {
		if !strings.Contains(changes, want) {
			t.Errorf("changes = %s, want %s", changes, want)
		}
	}
}

// hiddenCollection is the answer to a requester who cannot read the collection, or
// whose blueprint names one that the namespace does not have.
const hiddenCollection = "the namespace does not have the collection of the blueprint," +
	" or the requester needs the action collection:create-unit on it"

// TestRequestsSubmitCollectionDenied proves that a requester with the action on
// the blueprint only is refused, that the refusal names the action, and that it
// names the collection only to a requester who can read it.
func TestRequestsSubmitCollectionDenied(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		text   string
		denied []identity.Action
	}{
		{
			"a reader of the collection",
			`the requester needs the action collection:create-unit on the collection "databases"`,
			[]identity.Action{identity.ActionCollectionCreateUnit},
		},
		{
			"a requester who cannot read it",
			hiddenCollection,
			[]identity.Action{identity.ActionCollectionCreateUnit, identity.ActionCollectionRead},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newRequestPorts(t)
			p.denied = tc.denied

			_, err := p.runSubmit(t, person(), submitOf(document("3")))
			if _, ok := errors.AsType[*selfservicesvc.CollectionDeniedError](err); !ok ||
				!errors.Is(err, identity.ErrDenied) || err.Error() != tc.text {
				t.Fatalf("Submit() = %v, want %q", err, tc.text)
			}

			checkDeniedCollection(t, p)
			checkCollectionWork(t, p)
		})
	}
}

// checkDeniedCollection checks what a denied create leaves: no write, and one
// entry that names the collection.
func checkDeniedCollection(t *testing.T, p *requestPorts) {
	t.Helper()

	if len(p.submitted) != 0 || len(p.entries) != 1 {
		t.Fatalf("%d writes and %d entries, want none and 1", len(p.submitted), len(p.entries))
	}

	// A check of the name would tell which names are in use.
	if slices.Contains(p.order, "name") {
		t.Errorf("calls = %v, want no check of the unit name", p.order)
	}

	e := &p.entries[0]
	if e.Outcome != audit.OutcomeDenied ||
		e.Reason != "the requester does not have collection:create-unit on the collection of the blueprint" {
		t.Errorf("entry = %s, %q", e.Outcome, e.Reason)
	}

	checkCollectionEntry(t, e)
}

// TestRequestsSubmitNoCollection proves that a create from a blueprint with no
// collection is refused, with a text that says what is wrong.
func TestRequestsSubmitNoCollection(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.version.Blueprint.CollectionID = ""
	checkFailedCheck(t, p, document("3"), string(selfservice.FailureCollection))

	_, err := p.runSubmit(t, person(), submitOf(document("3")))

	failed, ok := errors.AsType[*selfservice.CheckError](err)
	if !ok || !strings.HasPrefix(failed.Failures[0].Message, "The blueprint names no collection") {
		t.Errorf("Submit() = %v, want a text about the missing collection", err)
	}

	if len(p.collectAsked) != 0 {
		t.Errorf("CollectionName(%v), want no read", p.collectAsked)
	}
}

// TestRequestsSubmitHidesTheCollection proves that a collection that the namespace
// does not have gives the answer of one that the requester cannot read. Only the
// audit entry tells them apart.
func TestRequestsSubmitHidesTheCollection(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		change func(p *requestPorts)
		name   string
		reads  int
	}{
		{func(p *requestPorts) { p.version.Blueprint.CollectionID = "col-gone" }, "a deleted collection", 1},
		{func(p *requestPorts) { p.collectionNS = "billing" }, "a collection of another namespace", 1},
		{
			func(p *requestPorts) {
				p.version.Blueprint.CollectionID = "col-gone"
				p.denied = []identity.Action{identity.ActionCollectionRead}
			},
			"a deleted collection and a requester who can make units in each collection", 1,
		},
		{func(p *requestPorts) { p.version.Blueprint.CollectionID = "../databases" }, "an ID that is not valid", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newRequestPorts(t)
			p.denied = []identity.Action{identity.ActionCollectionCreateUnit, identity.ActionCollectionRead}
			tc.change(p)

			_, err := p.runSubmit(t, person(), submitOf(document("3")))
			checkHiddenCollection(t, err)
			checkCollectionWork(t, p)

			if len(p.collectAsked) != tc.reads || len(p.submitted) != 0 || len(p.entries) != 1 {
				t.Fatalf("%d reads, %d writes and %d entries, want %d, none and 1",
					len(p.collectAsked), len(p.submitted), len(p.entries), tc.reads)
			}

			if e := &p.entries[0]; e.Outcome != audit.OutcomeDenied ||
				e.Reason != "the namespace does not have the collection of the blueprint" {
				t.Errorf("entry = %s, %q", e.Outcome, e.Reason)
			}
		})
	}
}

// checkCollectionWork checks that a refusal asks the authorizer for the same two
// actions, whether the collection exists or not. So the time of the answer does
// not depend on it more than on the lookup.
func checkCollectionWork(t *testing.T, p *requestPorts) {
	t.Helper()

	var asked []identity.Action

	for i := range p.asked {
		if a := p.asked[i].action; a == identity.ActionCollectionCreateUnit || a == identity.ActionCollectionRead {
			asked = append(asked, a)
		}
	}

	want := []identity.Action{identity.ActionCollectionCreateUnit, identity.ActionCollectionRead}
	if !slices.Equal(asked, want) {
		t.Errorf("checks = %v, want %v", asked, want)
	}
}

// TestRequestsSubmitTellsAReaderThatTheCollectionIsGone proves that a requester
// who can read each collection of the namespace gets the exact reason, also with
// no right to make a unit. The check is on the namespace.
func TestRequestsSubmitTellsAReaderThatTheCollectionIsGone(t *testing.T) {
	t.Parallel()

	for _, denied := range [][]identity.Action{nil, {identity.ActionCollectionCreateUnit}} {
		p := newRequestPorts(t)
		p.version.Blueprint.CollectionID, p.denied = "col-gone", denied

		_, err := p.runSubmit(t, person(), submitOf(document("3")))

		failed, ok := errors.AsType[*selfservice.CheckError](err)
		if !ok || failed.Failures[0].Code != selfservice.FailureCollection ||
			!strings.HasPrefix(failed.Failures[0].Message, "The namespace does not have the collection") {
			t.Fatalf("Submit() = %v, want that the collection is gone", err)
		}

		last := p.asked[len(p.asked)-1]
		if last.action != identity.ActionCollectionRead || last.object.Kind != selfservice.ObjectNamespace ||
			last.object.Namespace != "payments" || last.object.Unit != (identity.Object{}) {
			t.Errorf("last check = %+v, want collection:read on the namespace", last)
		}

		if len(p.submitted) != 0 || len(p.entries) != 1 || p.entries[0].Outcome != audit.OutcomeDenied ||
			p.entries[0].Reason != "the namespace does not have the collection of the blueprint" {
			t.Errorf("%d writes and the entries %+v, want none and one denial", len(p.submitted), p.entries)
		}
	}
}

func checkHiddenCollection(t *testing.T, err error) {
	t.Helper()

	denied, ok := errors.AsType[*selfservicesvc.CollectionDeniedError](err)
	if !ok || denied.Collection != "" || !errors.Is(err, identity.ErrDenied) || err.Error() != hiddenCollection {
		t.Fatalf("Submit() = %v, want %q", err, hiddenCollection)
	}
}

// TestRequestsSubmitCollectionFault proves that a failed read or check refuses the
// submit and is no answer about the request.
func TestRequestsSubmitCollectionFault(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(p *requestPorts){
		"read of the collection": func(p *requestPorts) { p.collectErr = errPort },
		"check of the create":    func(p *requestPorts) { p.authFault = identity.ActionCollectionCreateUnit },
		"check of the read": func(p *requestPorts) {
			p.denied, p.authFault = []identity.Action{identity.ActionCollectionCreateUnit}, identity.ActionCollectionRead
		},
	} {
		p := newRequestPorts(t)
		change(p)

		_, err := p.runSubmit(t, person(), submitOf(document("3")))
		if !errors.Is(err, errPort) || len(p.submitted) != 0 || len(p.entries) != 1 ||
			p.entries[0].Outcome != audit.OutcomeFailure {
			t.Errorf("%s: Submit() = %v with %d writes and entries %+v", name, err, len(p.submitted), p.entries)
		}
	}
}

// TestRequestsSubmitChecksCollectionOfEachCreate proves that an update needs no
// action on the collection, and that each create does, also one of a request that
// has a unit: only the store knows whether that unit was deleted.
func TestRequestsSubmitChecksCollectionOfEachCreate(t *testing.T) {
	t.Parallel()

	p := newRequestPorts(t)
	p.withApplied(t)
	p.denied = []identity.Action{identity.ActionCollectionCreateUnit}

	if _, err := p.runSubmit(t, person(), submitOf(document("3"))); err != nil || len(p.collectAsked) != 0 {
		t.Fatalf("Submit(update) = %v with the reads %v, want no check", err, p.collectAsked)
	}

	p.request.Ensure = selfservice.EnsureAbsent

	if _, err := p.runSubmit(t, person(), submitOf(document("3"))); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("Submit(create for a request with a unit) = %v, want ErrDenied", err)
	}
}
