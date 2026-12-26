// Package profiletest is the conformance suite for profile.Store. Every
// built-in store runs it, and a custom store should too:
//
//	func TestProfileConformance(t *testing.T) {
//		t.Parallel()
//		profiletest.Run(t, func(t *testing.T) profiletest.Store { return newMyStore(t) })
//	}
package profiletest

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

// Store is every persistence port the suite exercises. The ports are fields
// because a store type cannot hold the List method of two of them.
type Store struct {
	Profiles   profile.Store
	Namespaces namespace.Store
	Audit      audit.Store
	// Records is the store of replay records that completes in the
	// transaction of a write.
	Records idempotency.Store
	// Sessions is the store of open sessions. A store that leaves it nil skips
	// the cases of the sessions.
	Sessions profile.Sessions
	// Attachments is the store of the profile attachments. A store that leaves
	// it nil skips the cases of the attachments.
	Attachments profile.Attachments
	// PlaceUnit makes a live workspace of the namespace, in the collection when
	// it is not empty, and returns the workspace and the collection with their
	// stable IDs. It makes the collection when it does not exist. A store that
	// sets Attachments sets this hook, the next two, NewUnit, DeleteUnit and
	// PurgeUnit.
	PlaceUnit func(t *testing.T, ns namespace.Name, name, collection string) (unit, coll identity.Object)
	// MoveUnit moves the unit from the collection from into the collection to,
	// and returns the collection to.
	MoveUnit func(t *testing.T, unit, from identity.Object, to string) identity.Object
	// RemakeCollection deletes the collection, which holds no unit, makes it
	// again with the same name and returns the new one.
	RemakeCollection func(t *testing.T, ns namespace.Name, name string) identity.Object
	// InsertAttachmentRow writes a row of the attachment table in the
	// namespace, with a raw write of the database and no check. The map holds
	// each other column by name. The row stands for a hostile row of a
	// restored backup. A store that leaves it nil skips the cases that use it.
	InsertAttachmentRow func(t *testing.T, ns namespace.Name, columns map[string]any) error
	// RunStatement runs one SQL statement that holds no argument, with no check
	// of the store. A case uses it to make the damaged rows of a restored
	// backup. A store that leaves it nil skips the cases that use it.
	RunStatement func(t *testing.T, statement string) error
	// DropAttachmentChecks turns off the CHECK constraints of the attachment
	// table, so that a case reaches the check behind them.
	DropAttachmentChecks func(t *testing.T)
	// Keys is the store of the data keys. The purge deletes the data key of
	// the profile in its transaction, and the cases of the purge read it
	// here.
	Keys secret.KeyStore
	// Remnants counts the stored rows that name the profile id of the
	// namespace ns: the profile row, its revisions, its sources, its reads, the reads of
	// other revisions that name it and its open sessions. The cases of the
	// purge check that a purge leaves none.
	Remnants func(t *testing.T, ns namespace.Name, id profile.ID) int
	// RenameTag gives the stored tag from of the profile id the name to, with
	// a raw write of the database and no check. It stands for a hostile row
	// of a restored backup. A store that leaves it nil skips the cases that
	// use it.
	RenameTag func(t *testing.T, id profile.ID, from, to string)
	// SetStoredLabel gives the stored label key of the profile id the key
	// newKey and the value newValue, with a raw write of the database and no
	// check. It stands for a hostile row of a restored backup. A store that
	// leaves it nil skips the cases that use it.
	SetStoredLabel func(t *testing.T, id profile.ID, key, newKey, newValue string)
	// NewUnit makes a live stack or workspace and returns it with its stable
	// ID. DeleteUnit deletes it so that a restore can bring it back, and
	// PurgeUnit removes it. A store that leaves them nil skips the cases that
	// use them.
	NewUnit    func(t *testing.T, ns, tool, name string) identity.Object
	DeleteUnit func(t *testing.T, unit identity.Object)
	PurgeUnit  func(t *testing.T, unit identity.Object)
	// Collation gives the label and source columns of the store a collation that
	// does not sort by byte, as a database made with another locale has. A
	// store whose order cannot change leaves it nil and skips the case.
	Collation func(t *testing.T)
}

// Factory returns a fresh, empty store for one subtest.
type Factory func(t *testing.T) Store

// Run runs every case of the suite against the stores that newStore returns.
func Run(t *testing.T, newStore Factory) {
	t.Helper()

	cases := []struct {
		name string
		test func(t *testing.T, s Store)
	}{
		{"create and read by name and by ID", testCreateAndGet},
		{"a name in use is a conflict", testDuplicateName},
		{"the same name in two namespaces is allowed", testNameInTwoNamespaces},
		{"a profile of another namespace is not found", testOtherNamespace},
		{"create refuses a first revision that is not number 1", testFirstRevisionNumber},
		{"a stale fence refuses every write", testFenced},
		{"a failed audit write leaves no profile", testAuditRollsBack},
		{"each write appends its audit entry", testAuditAppended},
		{"a write appends every entry in order", testAuditMany},
		{"a write with no audit entry is invalid and changes nothing", testAuditNone},
		{"list is ordered by name and pages", testListPages},
		{"list filters by folder and hides deleted profiles", testListFilters},
		{"save adds the next revision and moves the newest", testSave},
		{"save on a stale base is a conflict", testSaveStale},
		{"save refuses a revision number that is not base plus one", testSaveNumber},
		{"revision 0 is the newest and a missing revision is not found", testRevisionRead},
		{"revisions list newest first and page", testRevisionsList},
		{"delete frees the name and hides the profile", testDelete},
		{"delete on a stale revision is a conflict", testDeleteStale},
		{"the document is stored byte for byte", testDocumentBytes},
		{"a namespace holds at most the limit of profiles", testLimit},
		{"a write stores the answer of its request in its transaction", testCompletionStored},
		{"a failed write leaves the record of its request pending", testCompletionKeptPending},
		{"a write whose record is gone changes nothing", testCompletionLost},
	}

	runCases(t, newStore, cases)
	runCases(t, newStore, referrerCases())
	runCases(t, newStore, unitCases())
	runCases(t, newStore, lifecycleCases())
	runCases(t, newStore, tagCases())
	runCases(t, newStore, labelCases())
	runCases(t, newStore, retractCases())

	// The cases of the sessions run on a store that holds Sessions. A store
	// with no Sessions skips them.
	RunSessions(t, newStore)

	// The cases of the attachments run on a store that holds Attachments.
	RunAttachments(t, newStore)
}

// runCases runs each case as a parallel subtest on a fresh store.
func runCases[S any](t *testing.T, newStore func(t *testing.T) S, cases []struct {
	name string
	test func(t *testing.T, s S)
},
) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// epochMillis is the time of every write of the suite, in Unix milliseconds.
const epochMillis = 1_700_000_000_000

// subject is the principal of every write of the suite.
const subject = "alice"

// otherSubject is a second principal.
const otherSubject = "bob"

// doc is a small valid document.
const doc = "schemaVersion: 1\nvalues:\n  region: eu-west-1\n"

// Sizes of the pages that the cases ask for.
const (
	smallPage = 2
	firstPage = 3
	pageSize  = 5
	bigPage   = 10
)

// secondRevision is the number of the revision after the first.
const secondRevision = 2

func epoch() time.Time { return time.UnixMilli(epochMillis).UTC() }

func sha(n int) string { return fmt.Sprintf("%064x", n) }

func newNamespace(t *testing.T, s Store, name string) namespace.Namespace {
	t.Helper()

	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           epoch(),
		Name:                namespace.Name(name),
		PrimaryInstallation: "eu-west",
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.Namespaces.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace %q: %v", name, err)
	}

	return ns
}

func entry(ns namespace.Name, action string) audit.Entry {
	return audit.Entry{
		At: epoch(), Namespace: ns, Subject: subject, IDPSubject: "", TokenID: "", Action: action,
		Object: "namespace:" + ns.String(), Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "",
		UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "",
		PrincipalKind: "", JobID: "",
		Origin: nil,
	}
}

// entries is the audit entries of a write that appends one entry.
func entries(ns namespace.Name, action string) []audit.Entry {
	return []audit.Entry{entry(ns, action)}
}

func newProfile(ns namespace.Name, name string) (profile.Profile, profile.Revision) {
	id := profile.NewID()

	p := profile.Profile{
		ID: id, Namespace: ns, Name: profile.Name(name), Latest: 1, CreatedAt: epoch(), CreatedBy: subject,
		UpdatedAt: epoch(), DeletionProtection: false,
	}
	r := profile.Revision{
		Profile: id, Number: 1, Document: []byte(doc), SHA256: sha(1), Author: subject, CreatedAt: epoch(), Reason: "",
		Reads: nil, Units: nil, Retracted: nil,
	}

	return p, r
}

func anchor(ns namespace.Name, id profile.ID, latest int) profile.Anchor {
	return profile.Anchor{Namespace: ns, ID: id, Latest: latest}
}

// deletion is the soft delete of id at the newest revision latest, with the
// default recovery window from the epoch.
func deletion(ns namespace.Name, id profile.ID, latest int) profile.Deletion {
	return profile.Deletion{Anchor: anchor(ns, id, latest), PurgeAfter: purgeAfter()}
}

// purgeAfter is the end of the recovery window of a profile that the suite
// deletes at the epoch.
func purgeAfter() time.Time { return epoch().Add(profile.DeletedRetention) }

func filter(ns namespace.Name, folder string, after profile.Name, limit int) profile.Filter {
	return profile.Filter{Namespace: ns, Folder: folder, After: after, Limit: limit}
}

func create(t *testing.T, s Store, ns namespace.Namespace, name string) profile.Profile {
	t.Helper()

	p, r := newProfile(ns.Name, name)

	got, err := s.Profiles.Create(t.Context(), p, r, ns.Fence(), entries(ns.Name, "profile:write"))
	if err != nil {
		t.Fatalf("Create(%q): %v", name, err)
	}

	return got
}

func nextRevision(p profile.Profile, text string) profile.Revision {
	n := p.Latest + 1

	return profile.Revision{
		Profile: p.ID, Number: n, Document: []byte(text), SHA256: sha(n), Author: otherSubject,
		CreatedAt: epoch().Add(time.Second), Reason: "", Reads: nil, Units: nil, Retracted: nil,
	}
}

func save(t *testing.T, s Store, ns namespace.Namespace, p profile.Profile, text string) profile.Profile {
	t.Helper()

	got, err := s.Profiles.Save(t.Context(), anchor(ns.Name, p.ID, p.Latest), nextRevision(p, text), ns.Fence(),
		entries(ns.Name, "profile:write"))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	return got
}

func remove(t *testing.T, s Store, ns namespace.Namespace, p profile.Profile) {
	t.Helper()

	err := s.Profiles.Delete(t.Context(), deletion(ns.Name, p.ID, 0), ns.Fence(), entries(ns.Name, "profile:manage"))
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

func wantErr(t *testing.T, what string, err, want error) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Errorf("%s: error = %v, want %v", what, err, want)
	}
}
