package mfatest

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/session"
)

// firstGeneration is the session generation of a new person.
const firstGeneration = 1

// mustAddAt adds the passkey n of the person personID, which must have the
// session generation want-1, and fails unless the new one is want.
func mustAddAt(t *testing.T, s PasskeyStore, n int, personID string, want uint64) {
	t.Helper()

	got, err := s.AddPasskey(t.Context(), passkeyOf(n, personID), want-1, entry(passkeyObject(n), at(10+n)))
	if err != nil || got != want {
		t.Fatalf("add passkey %d = generation %d, %v; want %d", n, got, err, want)
	}
}

// testPasskeyGeneration proves that each change of a passkey ends the sessions
// of its person, and of no other person.
func testPasskeyGeneration(t *testing.T, s PasskeyStore) {
	t.Helper()

	first, second := mustBreakGlass(t, s, 1), mustPerson(t, s, 2)
	mustAddAt(t, s, 1, first, firstGeneration+1)
	mustAddAt(t, s, 2, first, firstGeneration+2)

	got, err := s.RemovePasskey(t.Context(), first, "pky-2", firstGeneration+2, entry(passkeyObject(2), at(50)))
	if err != nil || got != firstGeneration+3 {
		t.Fatalf("remove = generation %d, %v; want %d", got, err, firstGeneration+3)
	}

	err = s.RotatePasskey(
		t.Context(),
		first,
		"pky-1",
		passkeyOf(3, first),
		entry(passkeyObject(3), at(60)),
	)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}

	mustAddAt(t, s, 4, first, firstGeneration+5)
	mustAddAt(t, s, 5, second, firstGeneration+1)
}

// testPasskeyOtherGeneration proves that a sign-in that another change ended
// adds and removes no passkey, and that the store appends no entry for it.
func testPasskeyOtherGeneration(t *testing.T, s PasskeyStore) {
	t.Helper()

	pid := mustPerson(t, s, 1)
	mustAddAt(t, s, 1, pid, firstGeneration+1)

	_, err := s.AddPasskey(t.Context(), passkeyOf(2, pid), firstGeneration, entry(passkeyObject(2), at(20)))
	wantErr(t, "add with an ended sign-in", err, session.ErrGenerationChanged)

	_, err = s.RemovePasskey(t.Context(), pid, "pky-1", firstGeneration, entry(passkeyObject(1), at(21)))
	wantErr(t, "remove with an ended sign-in", err, session.ErrGenerationChanged)

	if n := count(t, s, pid); n != 1 {
		t.Fatalf("passkeys = %d, want 1", n)
	}

	wantEntries(t, s, passkeyObject(1), 1)
	wantEntries(t, s, passkeyObject(2), 0)
}
