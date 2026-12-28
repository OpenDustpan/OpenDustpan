package sessionkeytest

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/session"
)

// KeyStoreHarness is a session.KeyStore under test and a reader of the
// entries of the scope audit.ServerScope that it appended.
type KeyStoreHarness struct {
	Store   session.KeyStore
	Entries func(t *testing.T) []audit.Entry
	// EnterMaintenance puts the installation in maintenance mode.
	EnterMaintenance func(t *testing.T)
}

// itoa returns n in decimal.
func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}

// keyStoreStart() is the time of the first version of a case.
func keyStoreStart() time.Time {
	return time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
}

// wrapped returns a new version that seals from sealsFrom.
func wrapped(sealsFrom time.Time) session.WrappedKey {
	c := make([]byte, 60)
	_, _ = rand.Read(c)

	return session.WrappedKey{
		CreatedAt: sealsFrom.Add(-session.KeySealDelay), SealsFrom: sealsFrom, SealsUntil: time.Time{},
		RetiredAt: time.Time{}, ID: ident.NewID(session.KeyIDPrefix), WrapperID: "builtin-0123456789abcdef",
		Ciphertext: c,
	}
}

// keyEntry returns a valid entry of action on the version id.
func keyEntry(action, id string) audit.Entry {
	e := AdminEntry(keyStoreStart())
	e.Subject = "server"
	e.Action = action
	e.Object = "session-key:" + id

	return e
}

// badEntry returns an entry that fails validation: it has no subject.
func badEntry() audit.Entry {
	e := keyEntry(sessionkeysvc.ActionKeyAdded, unknownID)
	e.Subject = ""

	return e
}

// add stores k with a good entry, and fails t on an error.
func add(t *testing.T, s session.KeyStore, k session.WrappedKey) {
	t.Helper()
	wantOK(t, s.AddKey(t.Context(), k, keyEntry(sessionkeysvc.ActionKeyAdded, k.ID)))
}

// list returns the versions of s.
func list(t *testing.T, s session.KeyStore) []session.WrappedKey {
	t.Helper()

	ks, err := s.ListKeys(t.Context())
	wantOK(t, err)

	if ks == nil {
		return []session.WrappedKey{}
	}

	return ks
}

// ids returns the IDs of ks.
func ids(ks []session.WrappedKey) []string {
	out := make([]string, 0, len(ks))
	for i := range ks {
		out = append(out, ks[i].ID)
	}

	return out
}

// RunKeyStore runs the conformance suite of a session.KeyStore. The factory
// returns an empty store.
func RunKeyStore(t *testing.T, factory func(t *testing.T) KeyStoreHarness) {
	t.Helper()

	for name, fn := range keyStoreCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fn(t, factory(t))
		})
	}
}

func keyStoreCases() map[string]func(t *testing.T, h KeyStoreHarness) {
	return map[string]func(t *testing.T, h KeyStoreHarness){
		"AddThenListNewestFirst":                       keyStoreAddThenListNewestFirst,
		"AddEndsTheSealOfTheEarlierNewestAtSealsFrom":  keyStoreAddEndsTheSealOfTheEarlierNewestAtSealsFrom,
		"AddWithSealsFromBeforeTheCreationIsInvalid":   keyStoreAddWithSealsFromBeforeTheCreationIsInvalid,
		"AddOfATakenIDIsAlreadyExists":                 keyStoreAddOfATakenIDIsAlreadyExists,
		"AddOfAnInvalidKeyIsInvalid":                   keyStoreAddOfAnInvalidKeyIsInvalid,
		"AddOfAnIDOutsideThePatternIsInvalid":          keyStoreAddOfAnIDOutsideThePatternIsInvalid,
		"AnIDWithQuotesAndSemicolonsIsInvalid":         keyStoreAnIDWithQuotesAndSemicolonsIsInvalid,
		"AddWithABadAuditEntryChangesNothing":          keyStoreAddWithABadAuditEntryChangesNothing,
		"AddAppendsTheEntryInTheSameTransaction":       keyStoreAddAppendsTheEntryInTheSameTransaction,
		"ListOmitsRetiredKeys":                         keyStoreListOmitsRetiredKeys,
		"RetireOfAnUnknownKeyIsNotFound":               keyStoreRetireOfAnUnknownKeyIsNotFound,
		"RetireOfARetiredKeyIsRetired":                 keyStoreRetireOfARetiredKeyIsRetired,
		"RetireOfTheNewestKeyIsInvalid":                keyStoreRetireOfTheNewestKeyIsInvalid,
		"RetireWithOneBadIDChangesNothing":             keyStoreRetireWithOneBadIDChangesNothing,
		"RetireWithABadAuditEntryChangesNothing":       keyStoreRetireWithABadAuditEntryChangesNothing,
		"RetireThenAddKeepsTheRetiredVersionOutOfList": keyStoreRetireThenAddKeepsTheRetiredVersionOutOfList,
		"ConcurrentAddsKeepOneNewest":                  keyStoreConcurrentAddsKeepOneNewest,
		"FirstAddStoresTheVersionAndTheEntry":          keyStoreFirstAddStoresTheVersionAndTheEntry,
		"FirstAddWithAVersionKeepsIt":                  keyStoreFirstAddWithAVersionKeepsIt,
		"FirstAddOfABadInputChangesNothing":            keyStoreFirstAddOfABadInputChangesNothing,
		"ConcurrentFirstAddsKeepOneVersion":            keyStoreConcurrentFirstAddsKeepOneVersion,
		"MaintenanceModeRefusesEachWrite":              keyStoreMaintenanceModeRefusesEachWrite,
		"TheStoreKeepsOnlyWrappedKeys":                 keyStoreTheStoreKeepsOnlyWrappedKeys,
	}
}

// hasEntry reports whether entries holds an entry of the scope
// audit.ServerScope of action on object.
func hasEntry(entries []audit.Entry, action, object string) bool {
	for i := range entries {
		e := &entries[i]
		if e.Action != action || e.Namespace != audit.ServerScope {
			continue
		}

		if e.Object == object {
			return true
		}
	}

	return false
}

func keyStoreAddThenListNewestFirst(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	a, b := wrapped(keyStoreStart()), wrapped(keyStoreStart().Add(time.Hour))
	add(t, h.Store, a)
	add(t, h.Store, b)

	got := list(t, h.Store)
	if !slices.Equal(ids(got), []string{b.ID, a.ID}) {
		t.Fatalf("ListKeys = %v, want %v", ids(got), []string{b.ID, a.ID})
	}

	if !got[0].CreatedAt.Equal(b.CreatedAt) || !got[0].SealsFrom.Equal(b.SealsFrom) ||
		got[0].WrapperID != b.WrapperID || !bytes.Equal(got[0].Ciphertext, b.Ciphertext) {
		t.Fatalf("ListKeys[0] = %+v, want %+v", got[0], b)
	}
}

func keyStoreAddEndsTheSealOfTheEarlierNewestAtSealsFrom(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	a, b := wrapped(keyStoreStart()), wrapped(keyStoreStart().Add(time.Hour))
	add(t, h.Store, a)
	add(t, h.Store, b)

	got := list(t, h.Store)
	if !got[0].SealsUntil.IsZero() || !got[1].SealsUntil.Equal(b.SealsFrom) {
		t.Fatalf("SealsUntil = %v and %v, want zero and %v", got[0].SealsUntil, got[1].SealsUntil, b.SealsFrom)
	}
}

func keyStoreAddWithSealsFromBeforeTheCreationIsInvalid(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	k := wrapped(keyStoreStart())
	k.SealsFrom = k.CreatedAt.Add(-time.Millisecond)
	wantIs(t, h.Store.AddKey(t.Context(), k, keyEntry(sessionkeysvc.ActionKeyAdded, k.ID)), session.ErrInvalid)
}

func keyStoreAddOfATakenIDIsAlreadyExists(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	k := wrapped(keyStoreStart())
	add(t, h.Store, k)
	wantIs(t, h.Store.AddKey(t.Context(), k, keyEntry(sessionkeysvc.ActionKeyAdded, k.ID)), session.ErrAlreadyExists)
}

func keyStoreAddOfAnInvalidKeyIsInvalid(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	for name, change := range map[string]func(k *session.WrappedKey){
		"no ciphertext": func(k *session.WrappedKey) { k.Ciphertext = nil },
		"no wrapper":    func(k *session.WrappedKey) { k.WrapperID = "" },
		"no creation":   func(k *session.WrappedKey) { k.CreatedAt = time.Time{} },
		"retired":       func(k *session.WrappedKey) { k.RetiredAt = keyStoreStart() },
		"seals until":   func(k *session.WrappedKey) { k.SealsUntil = keyStoreStart().Add(time.Hour) },
	} {
		k := wrapped(keyStoreStart())
		change(&k)

		if err := h.Store.AddKey(t.Context(), k, keyEntry(sessionkeysvc.ActionKeyAdded, k.ID)); !errors.Is(err,
			session.ErrInvalid) {
			t.Fatalf("%s: AddKey = %v, want %v", name, err, session.ErrInvalid)
		}
	}

	if len(list(t, h.Store)) != 0 {
		t.Fatal("an invalid key was stored")
	}
}

func keyStoreAddOfAnIDOutsideThePatternIsInvalid(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	for _, id := range []string{"", "sk-AAAAAAAAAAAAAAAAAAAA", "sk-aaaa", "xx-aaaaaaaaaaaaaaaaaaaa", unknownID + "a"} {
		k := wrapped(keyStoreStart())
		k.ID = id
		wantIs(
			t,
			h.Store.AddKey(t.Context(), k, keyEntry(sessionkeysvc.ActionKeyAdded, unknownID)),
			session.ErrInvalid,
		)
	}
}

func keyStoreAnIDWithQuotesAndSemicolonsIsInvalid(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	k := wrapped(keyStoreStart())
	k.ID = "sk-a';drop table x;--aa"
	wantIs(t, h.Store.AddKey(t.Context(), k, keyEntry(sessionkeysvc.ActionKeyAdded, unknownID)), session.ErrInvalid)

	wantIs(t, h.Store.RetireKeys(t.Context(), []string{k.ID}, keyStoreStart(),
		keyEntry(sessionkeysvc.ActionKeyRetired, unknownID)), session.ErrInvalid)

	if len(list(t, h.Store)) != 0 {
		t.Fatal("a key with a hostile ID was stored")
	}
}

func keyStoreAddWithABadAuditEntryChangesNothing(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	k := wrapped(keyStoreStart())
	wantIs(t, h.Store.AddKey(t.Context(), k, badEntry()), audit.ErrInvalidEntry)

	if len(list(t, h.Store)) != 0 {
		t.Fatal("an add with a bad entry stored the key")
	}
}

func keyStoreAddAppendsTheEntryInTheSameTransaction(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	k := wrapped(keyStoreStart())
	add(t, h.Store, k)

	if !hasEntry(h.Entries(t), sessionkeysvc.ActionKeyAdded, "session-key:"+k.ID) {
		t.Fatalf("no entry %s of %s", sessionkeysvc.ActionKeyAdded, k.ID)
	}
}

func keyStoreListOmitsRetiredKeys(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	a, b := wrapped(keyStoreStart()), wrapped(keyStoreStart().Add(time.Hour))
	add(t, h.Store, a)
	add(t, h.Store, b)
	wantOK(t, h.Store.RetireKeys(t.Context(), []string{a.ID}, keyStoreStart().Add(2*time.Hour),
		keyEntry(sessionkeysvc.ActionKeyRetired, a.ID)))

	if got := ids(list(t, h.Store)); !slices.Equal(got, []string{b.ID}) {
		t.Fatalf("ListKeys = %v, want %v", got, []string{b.ID})
	}

	if !hasEntry(h.Entries(t), sessionkeysvc.ActionKeyRetired, "session-key:"+a.ID) {
		t.Fatal("the retire wrote no entry")
	}
}

func keyStoreRetireOfAnUnknownKeyIsNotFound(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	add(t, h.Store, wrapped(keyStoreStart()))
	wantIs(t, h.Store.RetireKeys(t.Context(), []string{unknownID}, keyStoreStart(),
		keyEntry(sessionkeysvc.ActionKeyRetired, unknownID)), session.ErrKeyNotFound)
}

func keyStoreRetireOfARetiredKeyIsRetired(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	a, b := wrapped(keyStoreStart()), wrapped(keyStoreStart().Add(time.Hour))
	add(t, h.Store, a)
	add(t, h.Store, b)

	e := keyEntry(sessionkeysvc.ActionKeyRetired, a.ID)
	wantOK(t, h.Store.RetireKeys(t.Context(), []string{a.ID}, keyStoreStart(), e))
	wantIs(t, h.Store.RetireKeys(t.Context(), []string{a.ID}, keyStoreStart(), e), session.ErrKeyRetired)
}

func keyStoreRetireOfTheNewestKeyIsInvalid(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	a, b := wrapped(keyStoreStart()), wrapped(keyStoreStart().Add(time.Hour))
	add(t, h.Store, a)
	add(t, h.Store, b)
	wantIs(t, h.Store.RetireKeys(t.Context(), []string{b.ID}, keyStoreStart(),
		keyEntry(sessionkeysvc.ActionKeyRetired, b.ID)), session.ErrInvalid)
}

func keyStoreRetireWithOneBadIDChangesNothing(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	a, b, c := wrapped(
		keyStoreStart(),
	), wrapped(
		keyStoreStart().Add(time.Hour),
	), wrapped(
		keyStoreStart().Add(2*time.Hour),
	)
	add(t, h.Store, a)
	add(t, h.Store, b)
	add(t, h.Store, c)
	wantIs(t, h.Store.RetireKeys(t.Context(), []string{a.ID, unknownID}, keyStoreStart(),
		keyEntry(sessionkeysvc.ActionKeyRetired, a.ID)), session.ErrKeyNotFound)

	if got := len(list(t, h.Store)); got != 3 {
		t.Fatalf("ListKeys has %d keys after a failed retire, want 3", got)
	}
}

func keyStoreRetireWithABadAuditEntryChangesNothing(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	a, b := wrapped(keyStoreStart()), wrapped(keyStoreStart().Add(time.Hour))
	add(t, h.Store, a)
	add(t, h.Store, b)
	wantIs(
		t,
		h.Store.RetireKeys(t.Context(), []string{a.ID}, keyStoreStart(), badEntry()),
		audit.ErrInvalidEntry,
	)

	if got := len(list(t, h.Store)); got != 2 {
		t.Fatalf("ListKeys has %d keys after a failed retire, want 2", got)
	}
}

func keyStoreRetireThenAddKeepsTheRetiredVersionOutOfList(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	a, b := wrapped(keyStoreStart()), wrapped(keyStoreStart().Add(time.Hour))
	add(t, h.Store, a)
	add(t, h.Store, b)
	wantOK(t, h.Store.RetireKeys(t.Context(), []string{a.ID}, keyStoreStart().Add(2*time.Hour),
		keyEntry(sessionkeysvc.ActionKeyRetired, a.ID)))

	c := wrapped(keyStoreStart().Add(3 * time.Hour))
	add(t, h.Store, c)

	got := list(t, h.Store)
	if !slices.Equal(ids(got), []string{c.ID, b.ID}) {
		t.Fatalf("ListKeys = %v, want %v", ids(got), []string{c.ID, b.ID})
	}

	if !got[1].SealsUntil.Equal(c.SealsFrom) || !got[0].SealsUntil.IsZero() {
		t.Fatalf("SealsUntil = %v and %v", got[0].SealsUntil, got[1].SealsUntil)
	}
}

func keyStoreConcurrentAddsKeepOneNewest(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	var wg sync.WaitGroup

	errs := make(chan error, 8)

	for i := range 8 {
		wg.Go(func() {
			k := wrapped(keyStoreStart().Add(time.Duration(i%3) * time.Minute))
			errs <- h.Store.AddKey(t.Context(), k, keyEntry(sessionkeysvc.ActionKeyAdded, k.ID))
		})
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		wantOK(t, err)
	}

	got := list(t, h.Store)
	if len(got) != 8 {
		t.Fatalf("ListKeys has %d keys, want 8", len(got))
	}

	var until time.Time

	for i := range got {
		k := &got[i]
		want := until
		if i == 0 || k.SealsFrom.Before(until) {
			until = k.SealsFrom
		}

		if i == 0 {
			want = time.Time{}
		}

		if !k.SealsUntil.Equal(want) {
			t.Fatalf("key %d of %s: SealsUntil = %v, want %v", i, fmt.Sprint(ids(got)), k.SealsUntil, want)
		}
	}
}

func keyStoreFirstAddStoresTheVersionAndTheEntry(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	k := wrapped(keyStoreStart())
	stored, err := h.Store.AddFirstKey(t.Context(), k, keyEntry(sessionkeysvc.ActionKeyAdded, k.ID))
	wantOK(t, err)
	if !stored {
		t.Fatal("the first add did not store the version")
	}
	wantIDs(t, h.Store, k.ID)

	if !hasEntry(h.Entries(t), sessionkeysvc.ActionKeyAdded, "session-key:"+k.ID) {
		t.Fatal("the add of the first version wrote no entry")
	}
}

func keyStoreFirstAddWithAVersionKeepsIt(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	a, b := wrapped(keyStoreStart()), wrapped(keyStoreStart().Add(time.Hour))
	add(t, h.Store, a)

	stored, err := h.Store.AddFirstKey(t.Context(), b, keyEntry(sessionkeysvc.ActionKeyAdded, b.ID))
	wantOK(t, err)
	if stored {
		t.Fatal("the second add stored another version")
	}
	wantIDs(t, h.Store, a.ID)

	if hasEntry(h.Entries(t), sessionkeysvc.ActionKeyAdded, "session-key:"+b.ID) {
		t.Fatal("a refused add wrote an entry")
	}
}

func wantFirstRefused(t *testing.T, h KeyStoreHarness, key session.WrappedKey, entry audit.Entry, want error) {
	t.Helper()
	stored, err := h.Store.AddFirstKey(t.Context(), key, entry)
	wantIs(t, err, want)
	if stored {
		t.Fatal("the refused add reported success")
	}
}

func keyStoreFirstAddOfABadInputChangesNothing(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	quoted, good := wrapped(keyStoreStart()), wrapped(keyStoreStart())
	quoted.ID = "sk-a';drop table x;--aa"

	wantFirstRefused(t, h, quoted, keyEntry(sessionkeysvc.ActionKeyAdded, unknownID), session.ErrInvalid)
	wantFirstRefused(t, h, good, badEntry(), audit.ErrInvalidEntry)
	wantIDs(t, h.Store)
}

func keyStoreConcurrentFirstAddsKeepOneVersion(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	const instances = 8

	var wg sync.WaitGroup

	type result struct {
		added bool
		err   error
	}
	results := make(chan result, instances)
	for range instances {
		wg.Go(func() {
			k := wrapped(keyStoreStart())
			added, err := h.Store.AddFirstKey(t.Context(), k, keyEntry(sessionkeysvc.ActionKeyAdded, k.ID))
			results <- result{added: added, err: err}
		})
	}
	wg.Wait()
	close(results)
	stored := 0
	for res := range results {
		wantOK(t, res.err)
		if res.added {
			stored++
		}
	}

	if got := len(list(t, h.Store)); stored != 1 || got != 1 {
		t.Fatalf("%d adds passed and the store lists %d versions, want 1 and 1", stored, got)
	}
}

func keyStoreMaintenanceModeRefusesEachWrite(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	first := wrapped(keyStoreStart())
	h.EnterMaintenance(t)

	wantFirstRefused(t, h, first, keyEntry(sessionkeysvc.ActionKeyAdded, first.ID), maintenance.ErrInMaintenance)
	wantIs(t, h.Store.AddKey(t.Context(), first, keyEntry(sessionkeysvc.ActionKeyAdded, first.ID)),
		maintenance.ErrInMaintenance)
	wantIs(t, h.Store.RetireKeys(t.Context(), []string{first.ID}, keyStoreStart(),
		keyEntry(sessionkeysvc.ActionKeyRetired, first.ID)), maintenance.ErrInMaintenance)
	wantIDs(t, h.Store)
}

// wantIDs fails t when s does not list the versions want, newest first.
func wantIDs(t *testing.T, s session.KeyStore, want ...string) {
	t.Helper()

	if got := ids(list(t, s)); !slices.Equal(got, want) {
		t.Fatalf("ListKeys = %v, want %v", got, want)
	}
}

func keyStoreTheStoreKeepsOnlyWrappedKeys(t *testing.T, h KeyStoreHarness) {
	t.Helper()

	k := wrapped(keyStoreStart())
	add(t, h.Store, k)

	got := list(t, h.Store)
	if !bytes.Equal(got[0].Ciphertext, k.Ciphertext) || got[0].WrapperID != k.WrapperID {
		t.Fatal("the store changed the wrapped key")
	}

	entries := h.Entries(t)
	for i := range entries {
		if bytes.Contains(fmt.Appendf(nil, "%+v", entries[i]), k.Ciphertext) {
			t.Fatal("an entry holds the wrapped key")
		}
	}
}
