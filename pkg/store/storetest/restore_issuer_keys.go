package storetest

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// RestoreIssuerStore is what the cases of the issuer keys need: a store that
// restores, and the issuer port.
type RestoreIssuerStore interface {
	RestoreShredStore
	IssuerSeeder
}

// RunRestoreIssuerKeys proves that a restore never makes a signing key active
// that was not active in the data before it. Every adapter must pass it.
func RunRestoreIssuerKeys(t *testing.T, newStore func(t *testing.T) RestoreIssuerStore) {
	t.Helper()

	for _, tc := range issuerRestoreCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
				t.Helper()
				tc.test(t, newStore, kind)
			})
		})
	}
}

// issuerDataKey writes a wrapped data key of ns. The restore never opens it, so
// the bytes of a sealed key are good.
func issuerDataKey(t *testing.T, s RestoreIssuerStore, ns namespace.Namespace, stack, wrapper string) {
	t.Helper()

	mustDo(t, "write a data key", s.ExecForTest(t.Context(), fmt.Sprintf(
		"INSERT INTO secret_keys (namespace, stack_id, wrapper_id, ciphertext, created_at_ms)"+
			" SELECT '%s', '%s', '%s', sealed, 1 FROM issuer_keys WHERE state = 'active'", ns.Name, stack, wrapper,
	)))
}

// issuerWorld is a namespace with an active, a next and a retired key.
type issuerWorld struct {
	ns   namespace.Namespace
	seed *seededIssuer
}

func seedIssuerWorld(t *testing.T, s RestoreIssuerStore) issuerWorld {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	seedBackupRecord(t, s)

	w := issuerWorld{ns: ns, seed: seedIssuerOf(t, s.IssuerPorts().Store, ns)}

	issuerDataKey(t, s, ns, "issuer", "wrapper-old")
	issuerDataKey(t, s, ns, "stk-other", "wrapper-old")

	return w
}

// rotate makes an emergency rotation: it deletes the active and the retired
// key, makes the next key active and adds a new next key.
func (w issuerWorld) rotate(t *testing.T, s RestoreIssuerStore) {
	t.Helper()

	at := now().Add(time.Hour)
	next := profile.Key{
		CreatedAt: at, ActivatedAt: time.Time{}, RetiredAt: time.Time{}, DeletedAt: time.Time{},
		ID: profile.NewKeyID(), Namespace: w.ns.Name, State: profile.KeyNext, Public: []byte("public-new"),
		Sealed: []byte("sealed-new"),
	}
	change := profile.KeyChange{
		Add: []profile.Key{next},
		Move: []profile.KeyMove{
			{At: at, ID: w.seed.keys[0].ID, From: profile.KeyActive, To: profile.KeyDeleted},
			{At: at, ID: w.seed.keys[2].ID, From: profile.KeyRetired, To: profile.KeyDeleted},
			{At: at, ID: w.seed.keys[1].ID, From: profile.KeyNext, To: profile.KeyActive},
		},
		Initial: false,
	}
	entry := lifecycleEntry(w.ns.Name, "namespace:manage-issuer")

	mustDo(t, "rotate the keys",
		s.IssuerPorts().Store.Apply(t.Context(), w.ns.Name, change, w.ns.Fence(), []audit.Entry{entry}))
	mustDo(t, "change the data key", s.ExecForTest(t.Context(), "UPDATE secret_keys SET wrapper_id = 'wrapper-new'"))
}

// checkIssuerEnded wants that no key of the namespace is left with a private
// part or as a key that a cloud may trust, and that the history names each one.
func checkIssuerEnded(t *testing.T, s RestoreIssuerStore, w issuerWorld) {
	t.Helper()

	live, err := s.IssuerPorts().Store.Live(t.Context(), w.ns.Name)
	if err != nil || len(live) != 0 {
		t.Errorf("keys after the restore = %+v, %v, want none", live, err)
	}

	history, err := s.IssuerPorts().Store.History(t.Context(), w.ns.Name)
	mustDo(t, "read the history of the keys", err)

	for i := range w.seed.keys {
		k := &w.seed.keys[i]

		deleted := slices.ContainsFunc(history, func(info profile.KeyInfo) bool {
			return info.ID == k.ID && info.State == profile.KeyDeleted && !info.DeletedAt.IsZero()
		})
		if !deleted {
			t.Errorf("history = %+v, want the deleted key %s", history, k.ID)
		}
	}

	checkNoCopyCheck(t, s, w)
}

// checkNoCopyCheck wants no result of a copy check: it names keys that ended.
func checkNoCopyCheck(t *testing.T, s RestoreIssuerStore, w issuerWorld) {
	t.Helper()

	set, err := s.IssuerPorts().Store.GetIssuerSettings(t.Context(), w.ns.Name)
	if err != nil || set.CopyCheck != nil {
		t.Errorf("copy check after the restore = %+v, %v, want none", set.CopyCheck, err)
	}
}

// issuerEntry is what a case wants of the audit log: the action, and the state
// of each key that the entry names.
type issuerEntry struct {
	keys   map[profile.KeyID]profile.KeyState
	action string
}

func checkIssuerEntry(t *testing.T, s RestoreIssuerStore, w issuerWorld, want *issuerEntry) {
	t.Helper()

	entries, err := s.AuditEntries(t.Context(), audit.ServerScope)
	mustDo(t, "read the audit log of the server", err)

	actions := []string{backup.ActionKeptIssuerKeys, backup.ActionEndedIssuerKeys, backup.ActionKeptIssuerKeysActive}
	found := slices.DeleteFunc(slices.Clone(entries), func(e audit.Entry) bool {
		return !slices.Contains(actions, e.Action)
	})

	if want == nil {
		if len(found) != 0 {
			t.Errorf("audit entries of issuer keys = %+v, want none", found)
		}

		return
	}

	if len(found) != 1 || found[0].Action != want.action || found[0].ObjectID != w.ns.ID.String() ||
		found[0].Reason == "" {
		t.Fatalf("audit entries of issuer keys = %+v, want one %s with a reason", found, want.action)
	}

	got := make(map[profile.KeyID]profile.KeyState, len(found[0].Changes))
	for _, c := range found[0].Changes {
		got[profile.KeyID(c.Key)] = profile.KeyState(c.New)
	}

	if len(got) != len(want.keys) {
		t.Errorf("keys of the entry = %v, want %v", got, want.keys)
	}

	for id, state := range want.keys {
		if got[id] != state {
			t.Errorf("entry names %s as %q, want %q", id, got[id], state)
		}
	}
}

// allEnded is the entry that names each key of w as deleted.
func (w issuerWorld) allEnded() *issuerEntry {
	keys := make(map[profile.KeyID]profile.KeyState, len(w.seed.keys))
	for i := range w.seed.keys {
		k := &w.seed.keys[i]

		keys[k.ID] = profile.KeyDeleted
	}

	return &issuerEntry{action: backup.ActionEndedIssuerKeys, keys: keys}
}

// issuerRows returns the rows of the keys and the copy check.
func issuerRows(t *testing.T, s RestoreIssuerStore, ns namespace.Name) string {
	t.Helper()

	keys, err := s.IssuerPorts().Store.Live(t.Context(), ns)
	mustDo(t, "read the keys", err)

	history, err := s.IssuerPorts().Store.History(t.Context(), ns)
	mustDo(t, "read the history", err)

	set, err := s.IssuerPorts().Store.GetIssuerSettings(t.Context(), ns)
	mustDo(t, "read the settings", err)

	slices.SortFunc(keys, func(a, b profile.Key) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(history, func(a, b profile.KeyInfo) int { return cmp.Compare(a.ID, b.ID) })

	return fmt.Sprintf("%+v %+v %+v", keys, history, set.CopyCheck)
}

func testRestoreKeepsRotation(
	t *testing.T, newStore func(t *testing.T) RestoreIssuerStore, kind RestoreKind,
) {
	t.Helper()

	s := newStore(t)
	w := seedIssuerWorld(t, s)
	export := exportShreds(t, s)
	w.rotate(t, s)
	mustDo(t, "drop the copy check", s.ExecForTest(t.Context(), "UPDATE issuer_settings SET copy_check = ''"))

	live := issuerRows(t, s, w.ns.Name)

	export.restore(t, s, kind)

	if got := issuerRows(t, s, w.ns.Name); got != live {
		t.Errorf("keys after the restore = %s, want the keys from before it %s", got, live)
	}

	for stack, want := range map[string]string{"issuer": "wrapper-new", "stk-other": "wrapper-old"} {
		rows := slices.DeleteFunc(dumpTable(t, s, "secret_keys"), func(row string) bool {
			return !strings.Contains(row, stack) || !strings.Contains(row, want)
		})
		if len(rows) != 1 {
			t.Errorf("data key %s after the restore: %d rows with %s, want 1", stack, len(rows), want)
		}
	}

	keys := map[profile.KeyID]profile.KeyState{
		w.seed.keys[0].ID: profile.KeyDeleted, w.seed.keys[1].ID: profile.KeyActive,
		w.seed.keys[2].ID: profile.KeyDeleted,
	}

	published, err := s.IssuerPorts().Store.Published(t.Context(), w.ns.Name)
	mustDo(t, "read the key set", err)

	for i := range published {
		k := &published[i]

		if k.State == profile.KeyNext {
			keys[k.ID] = profile.KeyNext
		}
	}

	checkIssuerEntry(t, s, w, &issuerEntry{action: backup.ActionKeptIssuerKeys, keys: keys})
}

func testRestoreSameIssuerKeys(
	t *testing.T, newStore func(t *testing.T) RestoreIssuerStore, kind RestoreKind,
) {
	t.Helper()

	s := newStore(t)
	w := seedIssuerWorld(t, s)
	live := issuerRows(t, s, w.ns.Name)

	exportShreds(t, s).restore(t, s, kind)

	if got := issuerRows(t, s, w.ns.Name); got != live {
		t.Errorf("keys after the restore = %s, want %s", got, live)
	}

	checkIssuerEntry(t, s, w, nil)
}

func testRestoreForeignIssuerKeys(
	t *testing.T, newStore func(t *testing.T) RestoreIssuerStore, kind RestoreKind,
) {
	t.Helper()

	other, here := newStore(t), newStore(t)
	w := seedIssuerWorld(t, other)
	seedIssuerWorld(t, here)

	exportShreds(t, other).restore(t, here, kind)
	checkIssuerEnded(t, here, w)
	checkIssuerEntry(t, here, w, w.allEnded())
}

func testRestoreIssuerForeignAndBack(
	t *testing.T, newStore func(t *testing.T) RestoreIssuerStore, kind RestoreKind,
) {
	t.Helper()

	other, here := newStore(t), newStore(t)
	seedIssuerWorld(t, other)
	w := seedIssuerWorld(t, here)
	own := exportShreds(t, here)

	exportShreds(t, other).restore(t, here, kind)
	own.restore(t, here, kind)

	// The installation cannot know what happened to its keys after the backup,
	// so they stay ended.
	checkIssuerEnded(t, here, w)
	checkIssuerEntry(t, here, w, w.allEnded())
}

func testRestoreMovedIssuerKeys(
	t *testing.T, newStore func(t *testing.T) RestoreIssuerStore, kind RestoreKind,
) {
	t.Helper()

	t.Run("another installation", func(t *testing.T) {
		t.Parallel()

		s := newStore(t)
		w := seedIssuerWorld(t, s)
		export := exportShreds(t, s)

		mustDo(
			t,
			"move the namespace",
			s.ExecForTest(t.Context(), "UPDATE namespaces SET primary_installation = 'us-east'"),
		)
		export.restore(t, s, kind)

		checkIssuerEnded(t, s, w)
		checkIssuerEntry(t, s, w, w.allEnded())
	})

	// The name is a part of the scope that seals a private key, so a key of the
	// same ID under another name does not open after the restore.
	t.Run("another name", func(t *testing.T) {
		t.Parallel()

		other, here := newStore(t), newStore(t)
		w := seedIssuerWorld(t, other)

		newNamespace(t, here, "moved")
		mustDo(t, "give the namespace the ID of the other", here.ExecForTest(
			t.Context(), "UPDATE namespaces SET id = '"+w.ns.ID.String()+"'",
		))

		exportShreds(t, other).restore(t, here, kind)
		checkIssuerEnded(t, here, w)
		checkIssuerEntry(t, here, w, w.allEnded())
	})
}

func testRestoreUnreadIssuerKeys(
	t *testing.T, newStore func(t *testing.T) RestoreIssuerStore, kind RestoreKind,
) {
	t.Helper()

	for name, change := range map[string]string{
		"no table of keys":   "ALTER TABLE issuer_keys RENAME TO lost_keys",
		"a key with no part": "ALTER TABLE issuer_keys RENAME COLUMN sealed TO lost",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newStore(t)
			w := seedIssuerWorld(t, s)
			export := exportShreds(t, s)

			mustDo(t, "damage the live keys", s.ExecForTest(t.Context(), change))
			export.restore(t, s, kind)

			checkIssuerEnded(t, s, w)
			checkIssuerEntry(t, s, w, w.allEnded())
		})
	}
}

func testRestoreIssuerNoLiveKeys(
	t *testing.T, newStore func(t *testing.T) RestoreIssuerStore, kind RestoreKind,
) {
	t.Helper()

	s := newStore(t)
	w := seedIssuerWorld(t, s)
	export := exportShreds(t, s)

	for _, table := range []string{"issuer_keys", "issuer_settings"} {
		mustDo(t, "empty "+table, s.ExecForTest(t.Context(), "DELETE FROM "+table))
	}

	export.restore(t, s, kind)

	want := w.allEnded()
	want.action = backup.ActionKeptIssuerKeys

	checkIssuerEnded(t, s, w)
	checkIssuerEntry(t, s, w, want)
}

func testRestoreIssuerFresh(
	t *testing.T, newStore func(t *testing.T) RestoreIssuerStore, kind RestoreKind,
) {
	t.Helper()

	src, dst := newStore(t), newStore(t)
	w := seedIssuerWorld(t, src)

	exportShreds(t, src).restore(t, dst, kind)

	if got, want := issuerRows(t, dst, w.ns.Name), issuerRows(t, src, w.ns.Name); got != want {
		t.Errorf("keys after the restore = %s, want the keys of the backup %s", got, want)
	}

	checkIssuerEntry(t, dst, w, &issuerEntry{
		action: backup.ActionKeptIssuerKeysActive,
		keys: map[profile.KeyID]profile.KeyState{
			w.seed.keys[0].ID: profile.KeyActive, w.seed.keys[1].ID: profile.KeyNext,
		},
	})
}

type issuerRestoreCase struct {
	test func(t *testing.T, newStore func(t *testing.T) RestoreIssuerStore, kind RestoreKind)
	name string
}

func issuerRestoreCases() []issuerRestoreCase {
	return []issuerRestoreCase{
		{name: "a rotation after the backup stays", test: testRestoreKeepsRotation},
		{name: "a restore of the same keys changes nothing", test: testRestoreSameIssuerKeys},
		{name: "a namespace that the backup alone holds gets no key", test: testRestoreForeignIssuerKeys},
		{name: "the way back from a foreign backup brings no key back", test: testRestoreIssuerForeignAndBack},
		{name: "a namespace that moved gets no key", test: testRestoreMovedIssuerKeys},
		{name: "keys that nobody can read end the keys of the backup", test: testRestoreUnreadIssuerKeys},
		{name: "a namespace that lost its keys gets no key", test: testRestoreIssuerNoLiveKeys},
		{name: "an empty installation gets the keys of the backup", test: testRestoreIssuerFresh},
	}
}
