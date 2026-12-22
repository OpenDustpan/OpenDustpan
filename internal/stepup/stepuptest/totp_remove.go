package stepuptest

import (
	"testing"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/session"
)

// removed is the answer of a remove, and the objects of its two entries.
type removed struct {
	generation uint64
	err        error
	success    string
	refusal    string
}

// remove removes the factor id of person with the expected generation.
func (f *totpFixture) remove(person, id string, generation uint64) removed {
	f.t.Helper()
	e, refused := f.successEntry("remove"), f.entry("remove-refusal")
	r := stepup.TOTPRemoval{TOTPRef: stepup.TOTPRef{PersonID: person, ID: id}, Generation: generation}
	g, err := f.s.RemoveTOTP(f.t.Context(), r, e, refused)
	return removed{generation: g, err: err, success: e.Object, refusal: refused.Object}
}

func testRemove(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	live := f.mustBegin(at)
	f.enroll(factorTwo, []byte{2})
	// The fixture confirmed one factor, so the person has the generation 2.
	got := f.remove(personOne, factorOne, 2)
	if got.err != nil || got.generation != 3 {
		t.Fatalf("remove = generation %d, %v; want 3", got.generation, got.err)
	}
	countAbout(t, s, got.success, 1)
	countAbout(t, s, got.refusal, 0)
	wantErr(t, "factor after a remove", errOf(s.TOTP(t.Context(), personOne)), stepup.ErrNotFound)
	f.refuseAccept(live, firstStep, at, stepup.ErrNotFound)
	if again := f.confirmWith(factorTwo, confirmStep, 3); again.err != nil || again.generation != 4 {
		t.Fatalf("confirm of the pending factor = generation %d, %v; want 4", again.generation, again.err)
	}
}

func testRemoveOther(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	newPerson(t, s, personTwo)
	f.enroll(factorTwo, []byte{2})
	for _, ref := range []stepup.TOTPRef{
		{PersonID: personOne, ID: factorNine},
		{PersonID: personOne, ID: factorTwo},
		{PersonID: personTwo, ID: factorOne},
	} {
		got := f.remove(ref.PersonID, ref.ID, 0)
		wantErr(t, "remove of "+ref.ID+" of "+ref.PersonID, got.err, stepup.ErrNotFound)
		countAbout(t, s, got.success, 0)
		countAbout(t, s, got.refusal, 1)
	}
	if got := f.factorNow(); got.ID != factorOne {
		t.Fatalf("active factor = %s, want tot-1", got.ID)
	}
}

func testRemoveOtherGeneration(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	got := f.remove(personOne, factorOne, 9)
	wantErr(t, "remove with another generation", got.err, session.ErrGenerationChanged)
	countAbout(t, s, got.success, 0)
	countAbout(t, s, got.refusal, 0)
	if now := f.factorNow(); now.ID != factorOne {
		t.Fatalf("active factor = %s, want tot-1", now.ID)
	}
}

func testRemoveBadID(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	for _, ref := range []stepup.TOTPRef{
		{PersonID: badPerson, ID: factorOne}, {PersonID: "", ID: factorOne},
		{PersonID: personOne, ID: slashBad}, {PersonID: personOne, ID: ""},
	} {
		got := f.remove(ref.PersonID, ref.ID, 0)
		wantErr(t, "remove with a bad ID", got.err, stepup.ErrInvalid)
		countAbout(t, s, got.refusal, 1)
	}
	f.wantState(0, confirmStep, stateActive)
}
