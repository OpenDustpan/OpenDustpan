package agenttest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

var (
	errGrantCheckRefused = errors.New("the grant check refuses the protected role")
	errInjectedFailure   = errors.New("injected failure")
	errNoNamespaceReader = errors.New("the harness reads no namespace")
)

// GrantLister reads the current grants of one subject. access.Store meets
// it.
type GrantLister interface {
	GrantsOf(ctx context.Context, subject access.Subject) ([]access.Grant, error)
}

// EntryLister lists the audit entries of one scope. audit.Store meets it.
type EntryLister interface {
	List(ctx context.Context, ns namespace.Name, page audit.Page) (audit.Listing, error)
}

// NamespaceReader reads one namespace. namespace.Store meets it.
type NamespaceReader interface {
	GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// RecordReader is what the suite reads and writes of the principals outside
// the connect transaction: the sponsors. principal.Store meets it.
type RecordReader interface {
	CreatePrincipal(ctx context.Context, p principal.Principal, e audit.Entry) error
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
	GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error)
	DisablePrincipal(ctx context.Context, id string, e audit.Entry) error
}

// AgentReader reads the stored agent record. principal.AgentStore meets it.
type AgentReader interface {
	GetAgentRecord(ctx context.Context, principalID string) (principal.AgentRecord, []principal.AgentSponsor, error)
}

// NamespaceMaker reads and makes namespaces. namespace.Store meets it.
type NamespaceMaker interface {
	NamespaceReader
	CreateNamespace(ctx context.Context, ns namespace.Namespace) error
}

// ConnectStoreHarness is one fresh store for one case of the connect suite:
// the port agent.ConnectStore with the reads that check what it wrote.
// Every write of the suite is new, so the reads start empty.
//
// FailAt makes each later ConnectModel of this store fail at the named step,
// one of FakeConnectStoreSteps: the insert of the agent principal, of a
// sponsor row, of the agent record, of a grant, or the append of an audit
// entry. An SQL adapter breaks the insert into the table of that step, for
// example with a trigger. FailAt fails the test for a step it does not know.
type ConnectStoreHarness struct {
	Connect    agent.ConnectStore
	Records    RecordReader
	Agents     AgentReader
	Grants     GrantLister
	Entries    EntryLister
	Namespaces NamespaceMaker
	FailAt     func(t *testing.T, step string)
	// SeedGrant stores one grant outside the connect transaction, as another
	// subject holds it before the connect. It is nil when the adapter cannot
	// store a grant without the access service; the suite then skips the
	// case of the taken grant ID.
	SeedGrant func(t *testing.T, g access.Grant, e audit.Entry)
	// SeedAgentRecord stores the agent record of principalID without its
	// principal row. It is nil when the adapter cannot make that state; the
	// suite then skips the case of the stored record.
	SeedAgentRecord func(t *testing.T, principalID string)
}

// ConnectStoreFactory returns a fresh harness for one case.
type ConnectStoreFactory func(t *testing.T) ConnectStoreHarness

// ConnectStoreSuite runs the conformance suite of the port
// agent.ConnectStore against the harness that f makes.
func ConnectStoreSuite(t *testing.T, f ConnectStoreFactory) {
	t.Helper()

	t.Run("rolls back at each step", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRollsBackAtEachStep(t, f)
	})

	t.Run("writes one audit entry for each write", func(t *testing.T) {
		t.Parallel()
		testConnectStoreWritesOneAuditEntryForEachWrite(t, f(t))
	})

	t.Run("rolls back when the grant check refuses", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRollsBackWhenTheGrantCheckRefuses(t, f(t))
	})

	t.Run("checks the fence", func(t *testing.T) {
		t.Parallel()
		testConnectStoreChecksTheFence(t, f(t))
	})

	t.Run("refuses hostile writes", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRefusesHostileWrites(t, f(t))
	})

	t.Run("refuses a second connect with the subject taken", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRefusesASecondConnect(t, f(t))
	})

	t.Run("refuses a stored record without its principal", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRefusesAStoredRecordWithoutPrincipal(t, f(t))
	})

	t.Run("refuses a taken grant ID", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRefusesATakenGrantID(t, f(t))
	})

	t.Run("refuses a zero write", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRefusesAZeroWrite(t, f(t))
	})

	t.Run("refuses an invalid audit entry before it reads the fence", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRefusesAnInvalidEntryBeforeTheFence(t, f(t))
	})

	t.Run("refuses the subject dusty under another ID", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRefusesTheSubjectUnderAnotherID(t, f(t))
	})

	t.Run("refuses an ID that another subject holds", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRefusesAnIDOfAnotherSubject(t, f(t))
	})

	t.Run("refuses a grant on a namespace that the store does not hold", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRefusesAnUnstoredNamespace(t, f(t))
	})

	t.Run("refuses a grant ID repeated in one write", func(t *testing.T) {
		t.Parallel()
		testConnectStoreRefusesARepeatedGrantID(t, f(t))
	})
}

// testConnectStoreRefusesTheSubjectUnderAnotherID is a case of
// ConnectStoreSuite: the store holds the subject dusty under another
// principal ID, so a write for the ID prn-connect-test takes only the
// subject. The write answers ErrConnectSubjectTaken and stores nothing.
// The check of the ID cannot refuse it, so the check of the subject must.
func testConnectStoreRefusesTheSubjectUnderAnotherID(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	ctx := t.Context()
	sponsor := makePerson(t, h)

	first, err := tryConnectWriteOfAgent(t, sponsor, func(p *principal.Principal) { p.ID = "prn-connect-other" })
	if err != nil {
		t.Fatalf("NewConnectWrite of the first agent = %v, want nil", err)
	}

	if err = h.Connect.ConnectModel(ctx, first); err != nil {
		t.Fatalf("first ConnectModel = %v, want nil", err)
	}

	before := serverEntryCount(ctx, t, h)

	err = h.Connect.ConnectModel(ctx, connectWrite(t, sponsor))
	if !errors.Is(err, agent.ErrConnectSubjectTaken) {
		t.Fatalf("ConnectModel of the subject dusty under another ID = %v, want ErrConnectSubjectTaken", err)
	}

	stored, err := h.Records.GetPrincipalBySubject(ctx, "dusty")
	if err != nil || stored.ID != "prn-connect-other" {
		t.Fatalf("GetPrincipalBySubject(dusty) = %q, %v, want prn-connect-other", stored.ID, err)
	}

	if _, err := h.Records.GetPrincipal(ctx, "prn-connect-test"); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("GetPrincipal(prn-connect-test) = %v, want ErrNotFound: the principal rolled back", err)
	}

	assertConnectStoredNoRecordGrantOrEntry(ctx, t, h, before)
}

// testConnectStoreRefusesAnIDOfAnotherSubject is a case of
// ConnectStoreSuite: the store holds the ID prn-connect-test under another
// subject, so the write takes only the ID. The write answers
// ErrConnectSubjectTaken and stores nothing. The check of the subject cannot
// refuse it, so the check of the ID must.
func testConnectStoreRefusesAnIDOfAnotherSubject(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	ctx := t.Context()
	sponsor := makePerson(t, h)

	holder := connectAgent("holder@example.com")
	holder.Kind = principal.KindPerson

	if err := h.Records.CreatePrincipal(ctx, holder, serverEntry(principal.Ref(holder.ID))); err != nil {
		t.Fatalf("CreatePrincipal(%s) = %v, want nil", holder.ID, err)
	}

	before := serverEntryCount(ctx, t, h)

	err := h.Connect.ConnectModel(ctx, connectWrite(t, sponsor))
	if !errors.Is(err, agent.ErrConnectSubjectTaken) {
		t.Fatalf("ConnectModel of an ID of another subject = %v, want ErrConnectSubjectTaken", err)
	}

	stored, err := h.Records.GetPrincipal(ctx, holder.ID)
	if err != nil || stored.Subject != holder.Subject || stored.Kind != principal.KindPerson {
		t.Fatalf("GetPrincipal(%s) = %q of the kind %q, %v, want the person %q",
			holder.ID, stored.Subject, stored.Kind, err, holder.Subject)
	}

	assertConnectStoredNothing(ctx, t, h, before)
}

// testConnectStoreRefusesAnUnstoredNamespace is a case of ConnectStoreSuite:
// a ceiling grant on a namespace that the store does not hold answers
// ErrConnectFenceStale and stores nothing.
func testConnectStoreRefusesAnUnstoredNamespace(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	ctx := t.Context()
	sponsor := makePerson(t, h)
	ns := namespace.Name("dusty-unstored")

	before := serverEntryCount(ctx, t, h)

	w := connectWriteIn(t, sponsor, []namespace.Name{ns}, []namespace.Fence{{Namespace: ns, FailoverVersion: 0}})

	err := h.Connect.ConnectModel(ctx, w)
	if !errors.Is(err, agent.ErrConnectFenceStale) {
		t.Fatalf("ConnectModel of a grant on an unstored namespace = %v, want ErrConnectFenceStale", err)
	}

	assertConnectStoredNothing(ctx, t, h, before)
}

// testConnectStoreRefusesARepeatedGrantID is a case of ConnectStoreSuite:
// two ceiling grants of one write with one ID answer access.ErrAlreadyExists
// and store nothing, so the second grant never replaces the first.
func testConnectStoreRefusesARepeatedGrantID(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	ctx := t.Context()
	sponsor := makePerson(t, h)

	p := connectAgent("dusty")
	ids := sponsorIDsOf([]principal.Principal{sponsor})

	grants := make([]agent.GrantWrite, 0, 2)
	for _, role := range []string{access.RoleAgentToolsRead, access.RoleAgentTools} {
		grants = append(grants, agent.GrantWrite{
			Grant: access.Grant{
				ExpiresAt: nil,
				CreatedAt: connectAt(2),
				Condition: nil,
				Object:    identity.ServerObject(),
				ID:        "grt-connect-test-1",
				Role:      role,
				CreatedBy: "admin",
				Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: p.ID},
			},
			Fence: namespace.Fence{Namespace: "", FailoverVersion: 0},
			Check: allowCheck,
		})
	}

	entries := connectEntries(p, ids)
	for i := range grants {
		entries = append(entries, serverEntry(access.GrantIDRef(grants[i].Grant.ID)))
	}

	w, err := agent.NewConnectWrite(p, ids, grants, entries)
	if err != nil {
		t.Fatalf("NewConnectWrite = %v, want nil: the store must refuse it", err)
	}

	before := serverEntryCount(ctx, t, h)

	err = h.Connect.ConnectModel(ctx, w)
	if !errors.Is(err, access.ErrAlreadyExists) {
		t.Fatalf("ConnectModel of a grant ID repeated in one write = %v, want ErrAlreadyExists", err)
	}

	assertConnectStoredNothing(ctx, t, h, before)
}

// assertConnectStoredNoRecordGrantOrEntry reports when the connect left an
// agent record or a grant of prn-connect-test, or an audit entry after the
// before entries that the setup wrote. It does not read the principal with
// the subject dusty, which the setup can hold.
func assertConnectStoredNoRecordGrantOrEntry(ctx context.Context, t *testing.T, h ConnectStoreHarness, before int) {
	t.Helper()

	if _, _, err := h.Agents.GetAgentRecord(ctx, "prn-connect-test"); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("GetAgentRecord = %v, want ErrNotFound: the agent record rolled back", err)
	}

	grants, err := h.Grants.GrantsOf(ctx, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-connect-test"})
	if err != nil {
		t.Fatalf("GrantsOf = %v, want nil", err)
	}

	if len(grants) != 0 {
		t.Fatalf("GrantsOf = %d grants, want none: the grants rolled back", len(grants))
	}

	if got := serverEntryCount(ctx, t, h); got != before {
		t.Fatalf("List audit entries = %d entries, want the %d of the setup: the entries rolled back", got, before)
	}
}

// testConnectStoreRefusesAnInvalidEntryBeforeTheFence is the tenth case of
// ConnectStoreSuite: a write with a stale fence and an audit entry that
// fails validation answers the invalid entry, and stores no row. The stale
// fence refuses the write too, but only after the check of the entries
// before the transaction, so the answer names the entry. Without the check of
// the entry of the scope @server in checkEntryFences, the answer is
// ErrConnectFenceStale and the test fails.
func testConnectStoreRefusesAnInvalidEntryBeforeTheFence(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	ctx := t.Context()
	sponsor := makePerson(t, h)
	ns := makeNamespace(t, h, "dusty-entry-fence")

	fence, err := connectFence(t, h, ns)
	if err != nil {
		t.Fatalf("read the fence of %s: %v", ns, err)
	}

	stale := namespace.Fence{Namespace: fence.Namespace, FailoverVersion: fence.FailoverVersion + 1}

	before := serverEntryCount(ctx, t, h)

	w, err := tryConnectWriteForNamespaces(t, []principal.Principal{sponsor},
		[]namespace.Name{ns}, []namespace.Fence{stale}, func(e *audit.Entry) { e.Action = "" })
	if err != nil {
		t.Fatalf("NewConnectWrite = %v, want nil: the store must refuse it", err)
	}

	err = h.Connect.ConnectModel(ctx, w)
	if !errors.Is(err, audit.ErrInvalidEntry) || errors.Is(err, agent.ErrConnectFenceStale) {
		t.Fatalf("ConnectModel with a stale fence and an invalid entry = %v, want ErrInvalidEntry", err)
	}

	assertConnectStoredNothing(ctx, t, h, before)
}

// testConnectStoreRefusesASecondConnect is the sixth case of
// ConnectStoreSuite: a second write for the subject dusty answers
// ErrConnectSubjectTaken and stores no new row or entry.
func testConnectStoreRefusesASecondConnect(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	ctx := t.Context()
	sponsor := makePerson(t, h)

	if err := h.Connect.ConnectModel(ctx, connectWrite(t, sponsor)); err != nil {
		t.Fatalf("first ConnectModel = %v, want nil", err)
	}

	before := serverEntryCount(ctx, t, h)

	err := h.Connect.ConnectModel(ctx, connectWrite(t, sponsor))
	if !errors.Is(err, agent.ErrConnectSubjectTaken) {
		t.Fatalf("second ConnectModel = %v, want ErrConnectSubjectTaken", err)
	}

	if got := serverEntryCount(ctx, t, h); got != before {
		t.Fatalf("second ConnectModel left %d audit entries, want %d", got, before)
	}
}

// testConnectStoreRefusesAStoredRecordWithoutPrincipal is the seventh case of
// ConnectStoreSuite: a record that the store holds without its principal
// answers ErrConnectSubjectTaken and stores no new row or entry.
func testConnectStoreRefusesAStoredRecordWithoutPrincipal(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	if h.SeedAgentRecord == nil {
		t.Skip("the harness cannot store an agent record without its principal")
	}

	ctx := t.Context()
	sponsor := makePerson(t, h)

	h.SeedAgentRecord(t, "prn-connect-test")

	before := serverEntryCount(ctx, t, h)

	err := h.Connect.ConnectModel(ctx, connectWrite(t, sponsor))
	if !errors.Is(err, agent.ErrConnectSubjectTaken) {
		t.Fatalf("ConnectModel of a stored record without its principal = %v, want ErrConnectSubjectTaken", err)
	}

	assertConnectStoredNoPrincipalGrantOrEntry(ctx, t, h, before)
}

// testConnectStoreRefusesATakenGrantID is the eighth case of
// ConnectStoreSuite: a grant ID that another subject already holds refuses
// the write with access.ErrAlreadyExists and stores no new row or entry.
func testConnectStoreRefusesATakenGrantID(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	if h.SeedGrant == nil {
		t.Skip("the harness cannot store a grant outside the connect transaction")
	}

	ctx := t.Context()
	sponsor := makePerson(t, h)

	taken := access.Grant{
		ExpiresAt: nil,
		CreatedAt: connectAt(2),
		Condition: nil,
		Object:    identity.ServerObject(),
		ID:        "grt-connect-test-1",
		Role:      access.RoleAgentToolsRead,
		CreatedBy: "admin",
		Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: sponsor.ID},
	}

	h.SeedGrant(t, taken, serverEntry(access.GrantIDRef(taken.ID)))

	before := serverEntryCount(ctx, t, h)

	err := h.Connect.ConnectModel(ctx, connectWrite(t, sponsor))
	if !errors.Is(err, access.ErrAlreadyExists) {
		t.Fatalf("ConnectModel of a taken grant ID = %v, want ErrAlreadyExists", err)
	}

	assertConnectStoredNothing(ctx, t, h, before)
}

// testConnectStoreRefusesAZeroWrite is the ninth case of ConnectStoreSuite:
// the zero ConnectWrite, which skips NewConnectWrite, has no sponsor. The
// store refuses it with ErrConnectSponsorInvalid, or with an invalid
// principal when its principal check comes first, and stores nothing.
func testConnectStoreRefusesAZeroWrite(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	ctx := t.Context()
	before := serverEntryCount(ctx, t, h)

	err := h.Connect.ConnectModel(ctx, agent.ConnectWrite{})
	if !errors.Is(err, agent.ErrConnectSponsorInvalid) && !errors.Is(err, principal.ErrInvalid) {
		t.Fatalf("ConnectModel of the zero write = %v, want ErrConnectSponsorInvalid or ErrInvalid", err)
	}

	assertConnectStoredNothing(ctx, t, h, before)
}

// TestConnectStoreRollsBackAtEachStep is the first case of
// ConnectStoreSuite: a failure injected at the principal insert, the
// sponsor insert, the agent record, each grant and each audit append leaves
// no row of any write. Each step runs on a fresh store, with the failure
// that the FailAt hook of the harness injects.
func testConnectStoreRollsBackAtEachStep(t *testing.T, f ConnectStoreFactory) {
	t.Helper()

	for _, step := range FakeConnectStoreSteps() {
		t.Run(step, func(t *testing.T) {
			t.Parallel()

			h := f(t)
			if h.FailAt == nil {
				t.Fatal("the harness has no FailAt hook: the suite cannot inject a failure")
			}

			ctx := t.Context()
			sponsor := makePerson(t, h)

			h.FailAt(t, step)

			before := serverEntryCount(ctx, t, h)

			w := connectWrite(t, sponsor)
			if err := h.Connect.ConnectModel(ctx, w); err == nil {
				t.Fatalf("ConnectModel with a failure at %s = nil, want an error", step)
			}

			assertConnectStoredNothing(ctx, t, h, before)
		})
	}
}

// TestConnectStoreWritesOneAuditEntryForEachWrite is the second case of
// ConnectStoreSuite: one connect writes one audit entry for the principal,
// one for the agent record, one for each sponsor and one for each grant.
func testConnectStoreWritesOneAuditEntryForEachWrite(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	ctx := t.Context()
	sponsor := makePerson(t, h)

	before := serverEntryCount(ctx, t, h)

	w := connectWrite(t, sponsor)
	if err := h.Connect.ConnectModel(ctx, w); err != nil {
		t.Fatalf("ConnectModel = %v, want nil", err)
	}

	// One entry for the principal, one for the agent record, one for the
	// sponsor and one for the installation grant, after the entries that
	// the setup wrote.
	if got := serverEntryCount(ctx, t, h) - before; got != 4 {
		t.Fatalf("ConnectModel wrote %d audit entries, want 4", got)
	}
}

// TestConnectStoreRollsBackWhenTheGrantCheckRefuses is the third case of
// ConnectStoreSuite: a grant that the grant check refuses rolls back the
// principal and the sponsor.
func testConnectStoreRollsBackWhenTheGrantCheckRefuses(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	ctx := t.Context()
	sponsor := makePerson(t, h)

	before := serverEntryCount(ctx, t, h)

	w := connectWriteWithCheck(t, sponsor, func(context.Context, access.GrantReads) error {
		return errGrantCheckRefused
	})

	err := h.Connect.ConnectModel(ctx, w)
	if !errors.Is(err, agent.ErrConnectGrantRefused) {
		t.Fatalf("ConnectModel = %v, want ErrConnectGrantRefused", err)
	}

	assertConnectStoredNothing(ctx, t, h, before)
}

// TestConnectStoreChecksTheFence is the fourth case of ConnectStoreSuite: a
// stale fence stores no row.
func testConnectStoreChecksTheFence(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	ctx := t.Context()
	sponsor := makePerson(t, h)
	ns := makeNamespace(t, h, "dusty-fence")

	fence, err := connectFence(t, h, ns)
	if err != nil {
		t.Fatalf("read the fence of %s: %v", ns, err)
	}

	stale := namespace.Fence{Namespace: fence.Namespace, FailoverVersion: fence.FailoverVersion + 1}

	before := serverEntryCount(ctx, t, h)

	w := connectWriteIn(t, sponsor, []namespace.Name{ns}, []namespace.Fence{stale})
	err = h.Connect.ConnectModel(ctx, w)
	if !errors.Is(err, agent.ErrConnectFenceStale) {
		t.Fatalf("ConnectModel with a stale fence = %v, want ErrConnectFenceStale", err)
	}

	assertConnectStoredNothing(ctx, t, h, before)
}

// hostileConnectWrite is one hostile write of
// TestConnectStoreRefusesHostileWrites: the write stores no row.
type hostileConnectWrite struct {
	name string
	make func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error)
	// wantBuild is the sentinel that NewConnectWrite returns, or nil when
	// the constructor accepts the write and the store must refuse it.
	wantBuild error
	// wantStore is the sentinel that ConnectModel returns when the
	// constructor accepts the write, or nil when any error passes.
	wantStore error
}

// allowCheck allows every grant check of the suite helpers.
func allowCheck(context.Context, access.GrantReads) error {
	return nil
}

// sixPersons returns six distinct copies of the person sponsor. Only the IDs
// differ, so the write names six sponsors and no repeat.
func sixPersons(sponsor principal.Principal) []principal.Principal {
	sponsors := []principal.Principal{sponsor, sponsor, sponsor, sponsor, sponsor, sponsor}
	for i := range sponsors {
		sponsors[i].ID = fmt.Sprintf("prn-six-sponsor-%d", i)
	}

	return sponsors
}

// TestConnectStoreRefusesHostileWrites is the fifth case of
// ConnectStoreSuite: the hostile table of the port adapter. Each write
// stores no row, not even the principal or the sponsor.
func testConnectStoreRefusesHostileWrites(t *testing.T, h ConnectStoreHarness) {
	t.Helper()

	ctx := t.Context()
	sponsor := makePerson(t, h)
	disabled := makeDisabledPerson(t, h, "disabled@example.com")
	service := makeServicePrincipal(t, h, "svc-hostile")
	nsA := makeNamespace(t, h, "dusty-hostile-a")
	nsB := makeNamespace(t, h, "dusty-hostile-b")

	cases := hostileFenceWrites(nsA, nsB)
	cases = append(cases, hostileSponsorWrites(disabled, service)...)
	cases = append(cases, hostileShapeWrites()...)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runHostileConnectWrite(ctx, t, h, sponsor, tc)
		})
	}
}

// runHostileConnectWrite builds the write of tc and checks that the
// constructor or the store refuses it with the sentinel of tc, and that the
// store holds no row of it.
func runHostileConnectWrite(
	ctx context.Context, t *testing.T, h ConnectStoreHarness, sponsor principal.Principal, tc hostileConnectWrite,
) {
	t.Helper()

	before := serverEntryCount(ctx, t, h)

	w, err := tc.make(t, sponsor)
	if tc.wantBuild != nil {
		if !errors.Is(err, tc.wantBuild) {
			t.Fatalf("NewConnectWrite of %s = %v, want %v", tc.name, err, tc.wantBuild)
		}

		assertConnectStoredNothing(ctx, t, h, before)

		return
	}

	if err != nil {
		t.Fatalf("NewConnectWrite of %s = %v, want nil: the store must refuse it", tc.name, err)
	}

	err = h.Connect.ConnectModel(ctx, w)
	if err == nil {
		t.Fatalf("ConnectModel of %s = nil, want an error", tc.name)
	}

	if tc.wantStore != nil && !errors.Is(err, tc.wantStore) {
		t.Fatalf("ConnectModel of %s = %v, want %v", tc.name, err, tc.wantStore)
	}

	assertConnectStoredNothing(ctx, t, h, before)
}

// hostileFenceWrites returns the hostile writes of the fences and the audit
// entries, on the stored namespaces nsA and nsB.
func hostileFenceWrites(nsA, nsB namespace.Name) []hostileConnectWrite {
	return []hostileConnectWrite{
		{
			name: "a fence on a grant on the installation",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteWithFence(t, sponsor, namespace.Fence{Namespace: nsA, FailoverVersion: 0}, "")
			},
			wantBuild: nil,
			wantStore: nil,
		},
		{
			name: "a fence that names another namespace than its grant",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteForNamespaces(t, []principal.Principal{sponsor},
					[]namespace.Name{nsA}, []namespace.Fence{{Namespace: nsB, FailoverVersion: 0}})
			},
			wantBuild: nil,
			wantStore: nil,
		},
		{
			name: "an audit entry on a namespace that no grant names",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteWithFence(t, sponsor, namespace.Fence{Namespace: "", FailoverVersion: 0}, nsA)
			},
			wantBuild: nil,
			wantStore: nil,
		},
		{
			name: "an audit entry that fails validation (empty action)",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteWithEntry(t, sponsor, namespace.Fence{Namespace: "", FailoverVersion: 0},
					func(e *audit.Entry) { e.Action = "" })
			},
			wantBuild: nil,
			wantStore: nil,
		},
	}
}

// hostileSponsorWrites returns the hostile writes of the sponsors, with the
// stored disabled person disabled and the stored service principal service.
func hostileSponsorWrites(disabled, service principal.Principal) []hostileConnectWrite {
	return []hostileConnectWrite{
		{
			name: "no sponsor",
			make: func(t *testing.T, _ principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteForCheck(t, "dusty", nil, allowCheck)
			},
			wantBuild: agent.ErrConnectSponsorInvalid,
			wantStore: nil,
		},
		{
			name: "six sponsors",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteForCheck(t, "dusty", sixPersons(sponsor), allowCheck)
			},
			wantBuild: agent.ErrConnectSponsorInvalid,
			wantStore: nil,
		},
		{
			name: "a sponsor that is not a person",
			make: func(t *testing.T, _ principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteForCheck(t, "dusty", []principal.Principal{service}, allowCheck)
			},
			wantBuild: nil,
			wantStore: agent.ErrConnectSponsorInvalid,
		},
		{
			name: "a disabled sponsor",
			make: func(t *testing.T, _ principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteForCheck(t, "dusty", []principal.Principal{disabled}, allowCheck)
			},
			wantBuild: nil,
			wantStore: agent.ErrConnectSponsorInvalid,
		},
		{
			name: "a well-formed sponsor ID that the store does not hold",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				gone := sponsor
				gone.ID = "prn-sponsor-gone"

				return tryConnectWriteForCheck(t, "dusty", []principal.Principal{gone}, allowCheck)
			},
			wantBuild: nil,
			wantStore: agent.ErrConnectSponsorInvalid,
		},
		{
			name: "a repeated sponsor",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteForCheck(
					t, "dusty", []principal.Principal{sponsor, sponsor}, allowCheck,
				)
			},
			wantBuild: agent.ErrConnectSponsorInvalid,
			wantStore: nil,
		},
		{
			// Defense in depth: reaches the shape check of the sponsor ID in
			// NewConnectWrite, as if the principal validation did not run.
			name: "a sponsor ID that is not a principal ID",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				bad := sponsor
				bad.ID = "not-a-principal-id"

				return tryConnectWriteForCheck(t, "dusty", []principal.Principal{bad}, allowCheck)
			},
			wantBuild: agent.ErrConnectSponsorInvalid,
			wantStore: nil,
		},
	}
}

// hostileShapeWrites returns the hostile writes of the shape of the write:
// the entry count, the agent principal and the ceiling grants.
func hostileShapeWrites() []hostileConnectWrite {
	return []hostileConnectWrite{
		{
			name: "a write with one audit entry missing",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				p := connectAgent("dusty")
				ids := sponsorIDsOf([]principal.Principal{sponsor})

				grant := access.Grant{
					ExpiresAt: nil,
					CreatedAt: connectAt(2),
					Condition: nil,
					Object:    identity.ServerObject(),
					ID:        "grt-connect-test-1",
					Role:      access.RoleAgentToolsRead,
					CreatedBy: "admin",
					Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: p.ID},
				}

				// No entry for the grant.
				entries := connectEntries(p, ids)

				return agent.NewConnectWrite(p, ids, []agent.GrantWrite{
					{Grant: grant, Fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, Check: allowCheck},
				}, entries)
			},
			wantBuild: agent.ErrInvalid,
			wantStore: nil,
		},
		{
			name: "a subject that is not dusty",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteForCheck(t, "other", []principal.Principal{sponsor}, allowCheck)
			},
			wantBuild: agent.ErrInvalid,
			wantStore: nil,
		},
		{
			name: "an agent principal with no ID",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteOfAgent(t, sponsor, func(p *principal.Principal) { p.ID = "" })
			},
			wantBuild: agent.ErrInvalid,
			wantStore: nil,
		},
		{
			name: "a person with the subject dusty",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteOfAgent(t, sponsor, func(p *principal.Principal) {
					p.Kind = principal.KindPerson
				})
			},
			wantBuild: agent.ErrInvalid,
			wantStore: nil,
		},
		{
			name: "a grant of a role that is not a ceiling role",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteForCheck(
					t, "dusty", []principal.Principal{sponsor}, allowCheck, "admin",
				)
			},
			wantBuild: agent.ErrConnectGrantRefused,
			wantStore: nil,
		},
		{
			name: "a ceiling grant without its check",
			make: func(t *testing.T, sponsor principal.Principal) (agent.ConnectWrite, error) {
				t.Helper()

				return tryConnectWriteForCheck(t, "dusty", []principal.Principal{sponsor}, nil)
			},
			wantBuild: agent.ErrConnectGrantRefused,
			wantStore: nil,
		},
	}
}

// serverEntryCount returns the entries of the scope @server.
func serverEntryCount(ctx context.Context, t *testing.T, h ConnectStoreHarness) int {
	t.Helper()

	listing, err := h.Entries.List(ctx, audit.ServerScope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("List audit entries = %v, want nil", err)
	}

	return len(listing.Entries)
}

// connectFence reads the current fence of ns.
func connectFence(t *testing.T, h ConnectStoreHarness, ns namespace.Name) (namespace.Fence, error) {
	t.Helper()

	if h.Namespaces == nil {
		return namespace.Fence{Namespace: "", FailoverVersion: 0}, errNoNamespaceReader
	}

	got, err := h.Namespaces.GetNamespace(t.Context(), ns)
	if err != nil {
		return namespace.Fence{Namespace: "", FailoverVersion: 0}, err
	}

	return got.Fence(), nil
}

// assertConnectStoredNothing reports when the connect left a principal, an
// agent record, a grant or an audit entry after the before entries that the
// setup wrote.
func assertConnectStoredNothing(ctx context.Context, t *testing.T, h ConnectStoreHarness, before int) {
	t.Helper()

	assertConnectStoredNoPrincipalGrantOrEntry(ctx, t, h, before)

	if _, _, err := h.Agents.GetAgentRecord(ctx, "prn-connect-test"); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("GetAgentRecord = %v, want ErrNotFound: the agent record rolled back", err)
	}
}

// assertConnectStoredNoPrincipalGrantOrEntry reports when the connect left a
// principal, a grant or an audit entry after the before entries that the
// setup wrote.
func assertConnectStoredNoPrincipalGrantOrEntry(
	ctx context.Context, t *testing.T, h ConnectStoreHarness, before int,
) {
	t.Helper()

	if _, err := h.Records.GetPrincipalBySubject(ctx, "dusty"); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("GetPrincipalBySubject(dusty) = %v, want ErrNotFound: the principal rolled back", err)
	}

	grants, err := h.Grants.GrantsOf(ctx, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-connect-test"})
	if err != nil {
		t.Fatalf("GrantsOf = %v, want nil", err)
	}

	if len(grants) != 0 {
		t.Fatalf("GrantsOf = %d grants, want none: the grants rolled back", len(grants))
	}

	listing, err := h.Entries.List(ctx, audit.ServerScope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("List audit entries = %v, want nil", err)
	}

	if len(listing.Entries) != before {
		t.Fatalf(
			"List audit entries = %d entries, want the %d of the setup: the entries rolled back",
			len(listing.Entries),
			before,
		)
	}
}

// makePerson stores the person sponsor@example.com and returns it.
func makePerson(t *testing.T, h ConnectStoreHarness) principal.Principal {
	t.Helper()

	return makePrincipal(t, h, "sponsor@example.com", principal.KindPerson, principal.SourceLocal)
}

// makeDisabledPerson stores a disabled person and returns it.
func makeDisabledPerson(t *testing.T, h ConnectStoreHarness, subject string) principal.Principal {
	t.Helper()

	p := makePrincipal(t, h, subject, principal.KindPerson, principal.SourceLocal)

	disabledAt := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)

	disabled, err := h.Records.GetPrincipal(t.Context(), p.ID)
	if err != nil {
		t.Fatalf("GetPrincipal = %v, want nil", err)
	}

	disabled.DisabledAt = disabledAt

	if err := h.Records.DisablePrincipal(t.Context(), p.ID, serverEntry("principal:"+p.ID)); err != nil {
		t.Fatalf("DisablePrincipal = %v, want nil", err)
	}

	return disabled
}

// makeServicePrincipal stores a service principal and returns it.
func makeServicePrincipal(t *testing.T, h ConnectStoreHarness, subject string) principal.Principal {
	t.Helper()

	return makePrincipal(t, h, subject, principal.KindService, principal.SourceLocal)
}

// makePrincipal stores one principal and returns it.
func makePrincipal(
	t *testing.T, h ConnectStoreHarness, subject string, kind principal.Kind, source principal.Source,
) principal.Principal {
	t.Helper()

	p := principal.Principal{
		CreatedAt:   connectAt(1),
		UpdatedAt:   connectAt(1),
		DisabledAt:  time.Time{},
		ID:          "prn-sponsor-" + subject[:4],
		Subject:     subject,
		DisplayName: subject,
		Kind:        kind,
		Source:      source,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	if err := h.Records.CreatePrincipal(t.Context(), p, serverEntry(principal.Ref(p.ID))); err != nil {
		t.Fatalf("CreatePrincipal(%q) = %v, want nil", subject, err)
	}

	stored, err := h.Records.GetPrincipalBySubject(t.Context(), subject)
	if err != nil {
		t.Fatalf("GetPrincipalBySubject(%q) = %v, want nil", subject, err)
	}

	return stored
}

// connectAt returns a fixed instant minute minutes after a fixed base.
func connectAt(minute int) time.Time {
	return time.Date(2026, time.November, 20, 12, minute, 0, 0, time.UTC)
}

// serverEntry returns a valid audit entry in the scope @server.
func serverEntry(object string) audit.Entry {
	return audit.Entry{
		At:            connectAt(9),
		Namespace:     audit.ServerScope,
		Subject:       "admin",
		IDPSubject:    "",
		TokenID:       "",
		Action:        "server:manage-agent",
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "192.0.2.1",
		UserAgent:     "connectstore",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        "",
		Origin:        nil,
	}
}

// connectWrite builds a valid write for one sponsor and the installation
// grant only.
func connectWrite(t *testing.T, sponsor principal.Principal) agent.ConnectWrite {
	t.Helper()

	return connectWriteForRole(t, "dusty", []principal.Principal{sponsor}, access.RoleAgentToolsRead)
}

// connectWriteIn builds a valid write with one grant per namespace, each
// with the matching fence of fences.
func connectWriteIn(
	t *testing.T, sponsor principal.Principal, nss []namespace.Name, fences []namespace.Fence,
) agent.ConnectWrite {
	t.Helper()

	w, err := tryConnectWriteForNamespaces(t, []principal.Principal{sponsor}, nss, fences)
	if err != nil {
		t.Fatalf("NewConnectWrite = %v, want nil", err)
	}

	return w
}

// connectWriteWithCheck builds a valid write whose grant check runs check.
func connectWriteWithCheck(
	t *testing.T, sponsor principal.Principal, check access.GrantCheck,
) agent.ConnectWrite {
	t.Helper()

	w, err := tryConnectWriteForCheck(t, "dusty", []principal.Principal{sponsor}, check)
	if err != nil {
		t.Fatalf("NewConnectWrite = %v, want nil", err)
	}

	return w
}

// connectWriteForRole builds a write whose installation grant names role.
func connectWriteForRole(
	t *testing.T, subject string, sponsors []principal.Principal, role string,
) agent.ConnectWrite {
	t.Helper()

	w, err := tryConnectWriteForCheck(t, subject, sponsors, allowCheck, role)
	if err != nil {
		t.Fatalf("NewConnectWrite = %v, want nil", err)
	}

	return w
}

// tryConnectWriteForCheck builds a write whose installation grant runs
// check, and returns the error of NewConnectWrite for the hostile table.
func tryConnectWriteForCheck(
	t *testing.T,
	subject string,
	sponsors []principal.Principal,
	check access.GrantCheck,
	roles ...string,
) (agent.ConnectWrite, error) {
	t.Helper()

	role := access.RoleAgentToolsRead
	if len(roles) > 0 {
		role = roles[0]
	}

	p := connectAgent(subject)
	sponsorIDs := sponsorIDsOf(sponsors)

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: connectAt(2),
		Condition: nil,
		Object:    identity.ServerObject(),
		ID:        "grt-connect-test-1",
		Role:      role,
		CreatedBy: "admin",
		Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: p.ID},
	}

	entries := connectEntries(p, sponsorIDs)
	entries = append(entries, serverEntry(access.GrantIDRef(grant.ID)))

	return agent.NewConnectWrite(p, sponsorIDs, []agent.GrantWrite{
		{Grant: grant, Fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, Check: check},
	}, entries)
}

// tryConnectWriteOfAgent builds a write for one sponsor whose agent principal
// change alters, and returns the error of NewConnectWrite for the hostile
// table.
func tryConnectWriteOfAgent(
	t *testing.T, sponsor principal.Principal, change func(p *principal.Principal),
) (agent.ConnectWrite, error) {
	t.Helper()

	p := connectAgent("dusty")
	change(&p)

	ids := sponsorIDsOf([]principal.Principal{sponsor})

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: connectAt(2),
		Condition: nil,
		Object:    identity.ServerObject(),
		ID:        "grt-connect-test-1",
		Role:      access.RoleAgentToolsRead,
		CreatedBy: "admin",
		Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: p.ID},
	}

	entries := connectEntries(p, ids)
	entries = append(entries, serverEntry(access.GrantIDRef(grant.ID)))

	return agent.NewConnectWrite(p, ids, []agent.GrantWrite{
		{Grant: grant, Fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, Check: allowCheck},
	}, entries)
}

// tryConnectWriteWithFence builds a write for one sponsor whose installation
// grant carries the fence fence. When entryNS is not empty, the audit entry
// of the grant names the namespace entryNS instead of the scope @server.
func tryConnectWriteWithFence(
	t *testing.T, sponsor principal.Principal, fence namespace.Fence, entryNS namespace.Name,
) (agent.ConnectWrite, error) {
	t.Helper()

	return tryConnectWriteWithEntry(t, sponsor, fence, func(e *audit.Entry) {
		if entryNS != "" {
			e.Namespace = entryNS
		}
	})
}

// tryConnectWriteWithEntry builds a write with one grant on the installation,
// lets edit change the audit entry of that grant, and returns the error of
// NewConnectWrite.
func tryConnectWriteWithEntry(
	t *testing.T, sponsor principal.Principal, fence namespace.Fence, edit func(e *audit.Entry),
) (agent.ConnectWrite, error) {
	t.Helper()

	p := connectAgent("dusty")
	ids := sponsorIDsOf([]principal.Principal{sponsor})

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: connectAt(2),
		Condition: nil,
		Object:    identity.ServerObject(),
		ID:        "grt-connect-test-1",
		Role:      access.RoleAgentToolsRead,
		CreatedBy: "admin",
		Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: p.ID},
	}

	entry := serverEntry(access.GrantIDRef(grant.ID))
	edit(&entry)

	entries := connectEntries(p, ids)
	entries = append(entries, entry)

	return agent.NewConnectWrite(p, ids, []agent.GrantWrite{{Grant: grant, Fence: fence, Check: allowCheck}}, entries)
}

// tryConnectWriteForNamespaces builds a write with one grant per namespace,
// each with the matching fence of fences, and returns the error of
// NewConnectWrite. Each edit changes the audit entry of each namespace grant.
func tryConnectWriteForNamespaces(
	t *testing.T,
	sponsors []principal.Principal,
	nss []namespace.Name,
	fences []namespace.Fence,
	edits ...func(e *audit.Entry),
) (agent.ConnectWrite, error) {
	t.Helper()

	p := connectAgent("dusty")
	sponsorIDs := sponsorIDsOf(sponsors)

	grants := make([]agent.GrantWrite, 0, 1+len(nss))
	grants = append(grants, agent.GrantWrite{
		Grant: access.Grant{
			ExpiresAt: nil,
			CreatedAt: connectAt(2),
			Condition: nil,
			Object:    identity.ServerObject(),
			ID:        "grt-connect-test-1",
			Role:      access.RoleAgentToolsRead,
			CreatedBy: "admin",
			Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: p.ID},
		},
		Fence: namespace.Fence{Namespace: "", FailoverVersion: 0},
		Check: allowCheck,
	})

	entries := connectEntries(p, sponsorIDs)
	entries = append(entries, serverEntry(access.GrantIDRef(grants[0].Grant.ID)))

	for i, ns := range nss {
		grant := access.Grant{
			ExpiresAt: nil,
			CreatedAt: connectAt(2),
			Condition: nil,
			Object:    identity.NamespaceObject(ns),
			ID:        fmt.Sprintf("grt-connect-test-ns-%d", i),
			Role:      access.RoleAgentTools,
			CreatedBy: "admin",
			Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: p.ID},
		}
		fence := namespace.Fence{Namespace: ns, FailoverVersion: 0}
		if i < len(fences) {
			fence = fences[i]
		}
		grants = append(grants, agent.GrantWrite{Grant: grant, Fence: fence, Check: allowCheck})

		entry := serverEntry(access.GrantIDRef(grant.ID))
		for _, edit := range edits {
			edit(&entry)
		}

		entries = append(entries, entry)
	}

	return agent.NewConnectWrite(p, sponsorIDs, grants, entries)
}

// connectAgent returns the agent principal of a connect with the subject
// subject.
func connectAgent(subject string) principal.Principal {
	return principal.Principal{
		CreatedAt:   connectAt(2),
		UpdatedAt:   connectAt(2),
		DisabledAt:  time.Time{},
		ID:          "prn-connect-test",
		Subject:     subject,
		DisplayName: subject,
		Kind:        principal.KindAgent,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}
}

// sponsorIDsOf returns the IDs of sponsors, in order.
func sponsorIDsOf(sponsors []principal.Principal) []string {
	ids := make([]string, 0, len(sponsors))
	for i := range sponsors {
		ids = append(ids, sponsors[i].ID)
	}

	return ids
}

// connectEntries returns the audit entries of the principal p and of its
// sponsors, in the order of the connect.
func connectEntries(p principal.Principal, sponsorIDs []string) []audit.Entry {
	entries := make([]audit.Entry, 0, 3+len(sponsorIDs))
	entries = append(entries, serverEntry(principal.Ref(p.ID)), serverEntry("agent:"+p.ID))

	for _, id := range sponsorIDs {
		entries = append(entries, serverEntry("agent:"+p.ID+"#sponsor:"+id))
	}

	return entries
}

// makeNamespace records the namespace ns in the harness.
func makeNamespace(t *testing.T, h ConnectStoreHarness, name string) namespace.Name {
	t.Helper()

	ns := namespace.Name(name)

	created := namespace.Namespace{
		CreatedAt:           connectAt(0),
		ID:                  namespace.NewID(),
		Name:                ns,
		PrimaryInstallation: "",
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
		FailoverVersion:     0,
	}

	if err := h.Namespaces.CreateNamespace(t.Context(), created); err != nil {
		t.Fatalf("CreateNamespace(%s) = %v, want nil", name, err)
	}

	return ns
}

// FakeConnectStore is an in-memory agent.ConnectStore for the suite and for
// the service tests. SetFailStep fails ConnectModel at the named step: one
// of FakeConnectStoreSteps. A check that returns an error refuses the write
// with agent.ErrConnectGrantRefused.
type FakeConnectStore struct {
	mu         sync.Mutex
	principals map[string]principal.Principal
	bySubject  map[string]string
	records    map[string]fakeAgentRecord
	grants     map[string]access.Grant
	entries    []audit.Entry
	namespaces map[string]namespace.Namespace
	failStep   string
}

// fakeAgentRecord is the stored agent record of the fake.
type fakeAgentRecord struct {
	record   principal.AgentRecord
	sponsors []principal.AgentSponsor
}

// FakeConnectStoreSteps returns the steps that SetFailStep takes: the
// principal insert, the sponsor insert, the agent record, each grant and
// each audit append.
func FakeConnectStoreSteps() []string {
	return []string{"principal", "sponsor", "record", "grant", "entry"}
}

// NewFakeConnectStore returns an empty FakeConnectStore.
func NewFakeConnectStore() *FakeConnectStore {
	return &FakeConnectStore{
		mu:         sync.Mutex{},
		principals: map[string]principal.Principal{},
		bySubject:  map[string]string{},
		records:    map[string]fakeAgentRecord{},
		grants:     map[string]access.Grant{},
		entries:    nil,
		namespaces: map[string]namespace.Namespace{},
		failStep:   "",
	}
}

// StorePrincipal stores p outside the connect transaction, as a sponsor.
// It returns principal.ErrAlreadyExists when the ID or the subject is
// taken.
func (f *FakeConnectStore) StorePrincipal(p principal.Principal) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if _, ok := f.principals[p.ID]; ok {
		return principal.ErrAlreadyExists
	}

	if _, ok := f.bySubject[p.Subject]; ok {
		return principal.ErrAlreadyExists
	}

	f.principals[p.ID] = p
	f.bySubject[p.Subject] = p.ID

	return nil
}

// StoreGrant stores g outside the connect transaction, as another subject
// holds it before the connect. It returns access.ErrAlreadyExists when the
// ID is taken.
func (f *FakeConnectStore) StoreGrant(g access.Grant) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if _, ok := f.grants[g.ID]; ok {
		return access.ErrAlreadyExists
	}

	f.grants[g.ID] = g

	return nil
}

// StoreAgentRecord stores the agent record of principalID without its
// principal row, as a staged backup may hold it.
func (f *FakeConnectStore) StoreAgentRecord(principalID string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.records[principalID] = fakeAgentRecord{
		record: principal.AgentRecord{
			PrincipalID:     principalID,
			FallbackGroupID: "",
			CreatorID:       "",
			CreatedAt:       time.Time{},
		},
		sponsors: nil,
	}
}

// PrincipalBySubject returns the stored principal with the subject, or
// principal.ErrNotFound.
func (f *FakeConnectStore) PrincipalBySubject(subject string) (principal.Principal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	id, ok := f.bySubject[subject]
	if !ok {
		return principal.Principal{}, principal.ErrNotFound
	}

	return f.principals[id], nil
}

// PrincipalByID returns the stored principal with the ID id, or
// principal.ErrNotFound.
func (f *FakeConnectStore) PrincipalByID(id string) (principal.Principal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	p, ok := f.principals[id]
	if !ok {
		return principal.Principal{}, principal.ErrNotFound
	}

	return p, nil
}

// DisableStoredPrincipal disables the stored principal with the ID id at at.
func (f *FakeConnectStore) DisableStoredPrincipal(id string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	p, ok := f.principals[id]
	if !ok {
		return principal.ErrNotFound
	}

	if !p.DisabledAt.IsZero() {
		return principal.ErrDisabled
	}

	p.DisabledAt = at
	f.principals[id] = p

	return nil
}

// StoredAgentRecord returns the agent record of the principal principalID,
// or principal.ErrNotFound.
func (f *FakeConnectStore) StoredAgentRecord(
	principalID string,
) (principal.AgentRecord, []principal.AgentSponsor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	r, ok := f.records[principalID]
	if !ok {
		return principal.AgentRecord{}, nil, principal.ErrNotFound
	}

	out := make([]principal.AgentSponsor, 0, len(r.sponsors))
	out = append(out, r.sponsors...)

	return r.record, out, nil
}

// StoredGrants returns the stored grants of the subject.
func (f *FakeConnectStore) StoredGrants(subject access.Subject) []access.Grant {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []access.Grant

	for id := range f.grants {
		if f.grants[id].Subject == subject {
			out = append(out, f.grants[id])
		}
	}

	slices.SortFunc(out, func(a, b access.Grant) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		default:
			return 0
		}
	})

	return out
}

// StoredEntries returns the appended audit entries.
func (f *FakeConnectStore) StoredEntries() []audit.Entry {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.entries)
}

// StoreNamespace stores ns outside the connect transaction.
func (f *FakeConnectStore) StoreNamespace(ns namespace.Namespace) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if _, ok := f.namespaces[ns.Name.String()]; ok {
		return namespace.ErrAlreadyExists
	}

	f.namespaces[ns.Name.String()] = ns

	return nil
}

// NamespaceByName returns the stored namespace with the name name, or
// namespace.ErrNotFound.
func (f *FakeConnectStore) NamespaceByName(name namespace.Name) (namespace.Namespace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	ns, ok := f.namespaces[name.String()]
	if !ok {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return ns, nil
}

// SetFailStep fails the next ConnectModel at the named step, or disables
// the failure for "".
func (f *FakeConnectStore) SetFailStep(step string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.failStep = step
}

// SetNamespaceVersion sets the fence version that the fake checks ns
// against.
func (f *FakeConnectStore) SetNamespaceVersion(ns namespace.Name, version int64) {
	f.mu.Lock()
	defer f.mu.Unlock()

	stored, ok := f.namespaces[ns.String()]
	if !ok {
		stored = namespace.Namespace{
			CreatedAt:           time.Time{},
			ID:                  "",
			Name:                ns,
			PrimaryInstallation: "",
			Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
			FailoverVersion:     0,
		}
	}

	stored.FailoverVersion = version
	f.namespaces[ns.String()] = stored
}

// Principals returns the stored principals, sorted by ID.
func (f *FakeConnectStore) Principals() []principal.Principal {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := make([]principal.Principal, 0, len(f.principals))
	for id := range f.principals {
		out = append(out, f.principals[id])
	}

	slices.SortFunc(out, func(a, b principal.Principal) int {
		return strings.Compare(a.ID, b.ID)
	})

	return out
}

// Grants returns the stored grants, sorted by ID.
func (f *FakeConnectStore) Grants() []access.Grant {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := make([]access.Grant, 0, len(f.grants))
	for id := range f.grants {
		out = append(out, f.grants[id])
	}

	slices.SortFunc(out, func(a, b access.Grant) int {
		if a.ID < b.ID {
			return -1
		}

		return 1
	})

	return out
}

// Entries returns the appended audit entries.
func (f *FakeConnectStore) Entries() []audit.Entry {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.entries)
}

// ConnectModel implements agent.ConnectStore in memory: all writes commit
// together, or none does.
func (f *FakeConnectStore) ConnectModel(ctx context.Context, w agent.ConnectWrite) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	p := w.Principal()
	sponsorIDs := w.Sponsors()
	grants := w.Grants()
	entries := w.Entries()

	// The real stores check the entries before the transaction, so an invalid
	// entry is refused before any read of a fence or a row.
	if _, err := validEntries(entries, grants); err != nil {
		return err
	}

	if err := f.failAt("principal"); err != nil {
		return err
	}

	if err := f.checkFreshLocked(p); err != nil {
		return err
	}

	if err := f.failAt("sponsor"); err != nil {
		return err
	}

	if err := f.checkSponsorsLocked(sponsorIDs); err != nil {
		return err
	}

	if err := f.failAt("record"); err != nil {
		return err
	}

	record := stageAgentRecord(p.ID, sponsorIDs, entries)

	if err := f.failAt("grant"); err != nil {
		return err
	}

	if err := f.checkGrantsLocked(ctx, grants); err != nil {
		return err
	}

	if err := f.failAt("entry"); err != nil {
		return err
	}

	stagedEntries, err := validEntries(entries, grants)
	if err != nil {
		return err
	}

	f.commitLocked(p, record, grants, stagedEntries)

	return nil
}

// stageAgentRecord returns the agent record of the principal id with its
// sponsors, as the connect writes them. The sponsor entries start at index 2
// of entries, after the entries of the principal and of the record.
func stageAgentRecord(id string, sponsorIDs []string, entries []audit.Entry) fakeAgentRecord {
	sponsorEntries := entriesOf(entries, 2, len(sponsorIDs))

	staged := make([]principal.AgentSponsor, 0, len(sponsorIDs))
	for i, sponsorID := range sponsorIDs {
		staged = append(staged, principal.AgentSponsor{
			PrincipalID: id,
			SponsorID:   sponsorID,
			AddedBy:     sponsorIDs[0],
			AddedAt:     sponsorEntries[i].At,
		})
	}

	return fakeAgentRecord{
		record: principal.AgentRecord{
			PrincipalID:     id,
			FallbackGroupID: "",
			CreatorID:       sponsorIDs[0],
			CreatedAt:       entries[0].At,
		},
		sponsors: staged,
	}
}

// validEntries returns the entries when each one is valid and names the
// scope @server or the namespace of a grant, and the error of the first one
// that does not.
func validEntries(entries []audit.Entry, grants []agent.GrantWrite) ([]audit.Entry, error) {
	scopes := map[string]bool{audit.ServerScope.String(): true}
	for i := range grants {
		for _, ns := range grantNamespaces(grants[i].Grant) {
			scopes[ns] = true
		}
	}

	out := make([]audit.Entry, 0, len(entries))

	for i := range entries {
		if err := entries[i].Validate(); err != nil {
			return nil, err
		}

		if !scopes[entries[i].Namespace.String()] {
			return nil, fmt.Errorf("%w: the entry names %q, which no ceiling grant names",
				audit.ErrInvalidEntry, entries[i].Namespace)
		}

		out = append(out, entries[i])
	}

	return out, nil
}

// CheckSponsors runs the sponsor checks of ConnectModel on sponsorIDs, so that
// a test can reach the checks that agent.NewConnectWrite would refuse first.
// It returns the error of checkSponsorsLocked.
func (f *FakeConnectStore) CheckSponsors(sponsorIDs []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.checkSponsorsLocked(sponsorIDs)
}

// failAt returns an injected error when the fake fails at the named step.
func (f *FakeConnectStore) failAt(step string) error {
	if f.failStep == step {
		return fmt.Errorf("%w at %s", errInjectedFailure, step)
	}

	return nil
}

// checkFreshLocked returns agent.ErrConnectSubjectTaken when the ID or the
// subject of p, or the agent record of p, is stored.
func (f *FakeConnectStore) checkFreshLocked(p principal.Principal) error {
	if _, ok := f.principals[p.ID]; ok {
		return agent.ErrConnectSubjectTaken
	}

	if _, ok := f.bySubject[p.Subject]; ok {
		return agent.ErrConnectSubjectTaken
	}

	// Defense in depth: the checks above refuse a stored principal with this
	// ID or this subject. This check stays so that a record without its
	// principal row refuses the write too; it does not rely on those checks,
	// on NewConnectWrite, or on the primary key of the record table.
	if _, ok := f.records[p.ID]; ok {
		return agent.ErrConnectSubjectTaken
	}

	return nil
}

// commitLocked stores the principal, its agent record, its grants and its
// entries. The caller checked every write before it calls this method.
func (f *FakeConnectStore) commitLocked(
	p principal.Principal, record fakeAgentRecord, grants []agent.GrantWrite, entries []audit.Entry,
) {
	f.principals[p.ID] = p
	f.bySubject[p.Subject] = p.ID
	f.records[p.ID] = record

	for i := range grants {
		f.grants[grants[i].Grant.ID] = grants[i].Grant
	}

	f.entries = append(f.entries, entries...)
}

// checkSponsorsLocked returns agent.ErrConnectSponsorInvalid when a sponsor
// is repeated, is not stored, or is a service principal or a disabled
// person.
func (f *FakeConnectStore) checkSponsorsLocked(sponsorIDs []string) error {
	// Defense in depth: agent.NewConnectWrite and the connect service
	// refuse this count too; this check stays so that a zero-value write
	// cannot reach the staging of the record, which reads the first sponsor.
	if len(sponsorIDs) < 1 || len(sponsorIDs) > 5 {
		return fmt.Errorf("%w: %d sponsors, want 1 to 5", agent.ErrConnectSponsorInvalid, len(sponsorIDs))
	}

	seen := map[string]bool{}

	for _, id := range sponsorIDs {
		// Defense in depth: agent.NewConnectWrite refuses a repeated sponsor
		// too; this check stays so that a change of the constructor cannot
		// store one sponsor twice. It does not rely on the constructor.
		if seen[id] {
			return fmt.Errorf("%w: sponsor %q is repeated", agent.ErrConnectSponsorInvalid, id)
		}

		seen[id] = true

		// Defense in depth: the kind check below refuses the zero principal
		// of a missing sponsor too; this check stays so that a change of the
		// kind check cannot accept a sponsor that the store does not hold.
		sp, ok := f.findPrincipalLocked(id)
		if !ok {
			return fmt.Errorf("%w: sponsor %q is not stored", agent.ErrConnectSponsorInvalid, id)
		}

		// Defense in depth: the service validates the sponsors too; this
		// check stays so that a caller that skips the service cannot make
		// a service principal or a disabled person a sponsor.
		if sp.Kind != principal.KindPerson || !sp.DisabledAt.IsZero() {
			return agent.ErrConnectSponsorInvalid
		}
	}

	return nil
}

// checkFenceLocked returns agent.ErrConnectFenceStale when a namespace of the
// grant is not stored, or when the fence of the write is not the current
// fence of that namespace.
func (f *FakeConnectStore) checkFenceLocked(gw *agent.GrantWrite) error {
	nss := grantNamespaces(gw.Grant)
	if len(nss) == 0 && gw.Fence != (namespace.Fence{Namespace: "", FailoverVersion: 0}) {
		return fmt.Errorf("%w: a grant on the installation takes no fence", access.ErrInvalid)
	}

	for _, ns := range nss {
		stored, ok := f.namespaces[ns]
		if !ok {
			return agent.ErrConnectFenceStale
		}

		if gw.Fence.Namespace.String() != ns || gw.Fence.FailoverVersion != stored.FailoverVersion {
			return agent.ErrConnectFenceStale
		}
	}

	return nil
}

// checkGrantsLocked runs the fence check and the grant check of each grant
// of the write, and returns the error that refuses the write.
func (f *FakeConnectStore) checkGrantsLocked(ctx context.Context, grants []agent.GrantWrite) error {
	seen := make(map[string]bool, len(grants))

	for i := range grants {
		gw := &grants[i]

		// A repeated grant ID inside one write would store the last grant
		// over the first, as the primary key of the grant table refuses in
		// the SQL adapters.
		if seen[gw.Grant.ID] {
			return access.ErrAlreadyExists
		}

		seen[gw.Grant.ID] = true

		if err := f.checkFenceLocked(gw); err != nil {
			return err
		}

		if err := gw.Check(ctx, nil); err != nil {
			return fmt.Errorf("%w: %w", agent.ErrConnectGrantRefused, err)
		}

		if _, ok := f.grants[gw.Grant.ID]; ok {
			return access.ErrAlreadyExists
		}
	}

	return nil
}

// entriesOf returns the count entries of all starting at at.
func entriesOf(all []audit.Entry, at, count int) []audit.Entry {
	if at+count > len(all) {
		return make([]audit.Entry, count)
	}

	return all[at : at+count]
}

// findPrincipalLocked returns the principal with the ID id.
func (f *FakeConnectStore) findPrincipalLocked(id string) (principal.Principal, bool) {
	for key := range f.principals {
		if f.principals[key].ID == id {
			return f.principals[key], true
		}
	}

	var none principal.Principal

	return none, false
}

// grantNamespaces returns the namespaces of the object of g.
func grantNamespaces(g access.Grant) []string {
	ns := g.Object.Namespace()
	if ns == "" {
		return nil
	}

	return []string{ns.String()}
}

var _ agent.ConnectStore = (*FakeConnectStore)(nil)
