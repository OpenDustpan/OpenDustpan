package agent_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	principalpkg "opendustpan.org/opendustpan/pkg/principal"
)

var (
	errAgentRecordRead = errors.New("the directory cannot read the agent record")
	errGrantBuild      = errors.New("the grant check cannot be built")
	errGrantRefusing   = errors.New("the grant check refuses the ceiling grant")
	errStoreWrite      = errors.New("the store cannot write")
)

// denyAuthorizer denies every action.
type denyAuthorizer struct{}

func (denyAuthorizer) Authorize(
	_ context.Context, _ identity.Principal, _ identity.Action, _ identity.Object,
) error {
	return identity.ErrDenied
}

// allowAuthorizer allows every action.
type allowAuthorizer struct{}

func (allowAuthorizer) Authorize(
	_ context.Context, _ identity.Principal, _ identity.Action, _ identity.Object,
) error {
	return nil
}

// connectPrincipals is the principal directory of the connect tests: the
// sponsors that the fake store holds.
type connectPrincipals struct {
	fake *agenttest.FakeConnectStore
}

func (d connectPrincipals) GetPrincipalBySubject(
	_ context.Context, subject string,
) (principalpkg.Principal, error) {
	return d.fake.PrincipalBySubject(subject)
}

// connectNamespaces is the namespace directory of the connect tests.
type connectNamespaces struct {
	fake *agenttest.FakeConnectStore
}

func (d connectNamespaces) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	return d.fake.NamespaceByName(name)
}

// allowGrantChecks builds grant checks that allow every ceiling grant.
type allowGrantChecks struct{}

func (allowGrantChecks) ConnectGrantCheck(
	_ context.Context, _ identity.Principal, _ access.Grant,
) (access.GrantCheck, error) {
	return func(context.Context, access.GrantReads) error { return nil }, nil
}

// refusalLog records the audit entries of each refused connect.
type refusalLog struct {
	mu      sync.Mutex
	entries []audit.Entry
}

func (l *refusalLog) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.entries = append(l.entries, e)

	return e, nil
}

func (l *refusalLog) list() []audit.Entry {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.entries)
}

// countingStore counts each connect write that reaches the fake store, so a
// test proves that the service stops a write before the store does.
type countingStore struct {
	*agenttest.FakeConnectStore

	calls atomic.Int32
}

func (s *countingStore) ConnectModel(ctx context.Context, w agent.ConnectWrite) error {
	s.calls.Add(1)

	return s.FakeConnectStore.ConnectModel(ctx, w)
}

// newConnectService returns the connect service on the fake store, with an
// authorizer that allows each action.
func newConnectService(t *testing.T, fake *agenttest.FakeConnectStore) *agent.Service {
	t.Helper()

	return newConnectServiceWith(t, fake, fake, allowAuthorizer{}, &refusalLog{mu: sync.Mutex{}, entries: nil})
}

// newConnectServiceWith returns the connect service that writes through
// store and reads the principals and the namespaces of fake.
func newConnectServiceWith(
	t *testing.T,
	fake *agenttest.FakeConnectStore,
	store agent.ConnectStore,
	auth agent.Authorizer,
	log agent.RefusalAuditor,
) *agent.Service {
	t.Helper()

	svc, err := agent.NewService(agent.Config{
		Store:      store,
		Audit:      log,
		Principals: connectPrincipals{fake: fake},
		Namespaces: connectNamespaces{fake: fake},
		Authorizer: auth,
		Grants:     allowGrantChecks{},
		Now:        func() time.Time { return time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC) },
		NewID:      testIDs(),
	})
	if err != nil {
		t.Fatalf("NewService = %v, want nil", err)
	}

	return svc
}

// testIDs returns the ID source of one connect service: each call with a
// prefix returns the next number of that prefix, from 1. The first agent
// principal is prn-connect-test-1, and each grant has its own ID.
func testIDs() func(prefix string) string {
	var mu sync.Mutex

	next := map[string]int{}

	return func(prefix string) string {
		mu.Lock()
		defer mu.Unlock()

		next[prefix]++

		return fmt.Sprintf("%sconnect-test-%d", prefix, next[prefix])
	}
}

// connectParts holds the dependencies of one connect service of the
// refusal table: the store writes, and the three reads.
type connectParts struct {
	store      agent.ConnectStore
	log        agent.RefusalAuditor
	principals agent.PrincipalDirectory
	namespaces agent.NamespaceDirectory
	grants     agent.GrantChecks
}

// newConnectServiceParts returns the connect service of parts, with the
// test clock and the test IDs.
func newConnectServiceParts(t *testing.T, parts connectParts) *agent.Service {
	t.Helper()

	svc, err := agent.NewService(agent.Config{
		Store:      parts.store,
		Audit:      parts.log,
		Principals: parts.principals,
		Namespaces: parts.namespaces,
		Authorizer: allowAuthorizer{},
		Grants:     parts.grants,
		Now:        func() time.Time { return time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC) },
		NewID:      testIDs(),
	})
	if err != nil {
		t.Fatalf("NewService = %v, want nil", err)
	}

	return svc
}

// failingPrincipals fails the read of one subject, and reads the other
// subjects from the fake.
type failingPrincipals struct {
	fake        *agenttest.FakeConnectStore
	failSubject string
	err         error
}

func (d failingPrincipals) GetPrincipalBySubject(
	_ context.Context, subject string,
) (principalpkg.Principal, error) {
	if subject == d.failSubject {
		return principalpkg.Principal{}, d.err
	}

	return d.fake.PrincipalBySubject(subject)
}

// failingGrantChecks fails to build the check of each ceiling grant.
type failingGrantChecks struct {
	err error
}

func (c failingGrantChecks) ConnectGrantCheck(
	_ context.Context, _ identity.Principal, _ access.Grant,
) (access.GrantCheck, error) {
	return nil, c.err
}

// refusingGrantChecks builds a check that refuses each ceiling grant when
// the store runs it.
type refusingGrantChecks struct{}

func (refusingGrantChecks) ConnectGrantCheck(
	_ context.Context, _ identity.Principal, _ access.Grant,
) (access.GrantCheck, error) {
	return func(context.Context, access.GrantReads) error { return errGrantRefusing }, nil
}

// failingConnectStore refuses each write with err.
type failingConnectStore struct {
	*agenttest.FakeConnectStore

	err error
}

func (s failingConnectStore) ConnectModel(context.Context, agent.ConnectWrite) error {
	return s.err
}

// connectCaller returns the authenticated person of subject.
func connectCaller(subject, displayName string) identity.Principal {
	return identity.Principal{
		Subject:                subject,
		DisplayName:            displayName,
		Admin:                  false,
		TokenID:                "",
		TokenExpiresAt:         time.Time{},
		TemporaryAdministrator: false,
		TemporaryExpiresAt:     time.Time{},
		Kind:                   identity.KindPerson,
		Credential:             "",
		JobID:                  "",
	}
}

// connectSponsor stores a person sponsor and returns it with its caller.
func connectSponsor(t *testing.T, fake *agenttest.FakeConnectStore) (principalpkg.Principal, identity.Principal) {
	t.Helper()

	sponsor := principalpkg.Principal{
		CreatedAt:   time.Date(2026, time.November, 20, 11, 0, 0, 0, time.UTC),
		UpdatedAt:   time.Date(2026, time.November, 20, 11, 0, 0, 0, time.UTC),
		DisabledAt:  time.Time{},
		ID:          "prn-connect-sponsor",
		Subject:     "sponsor@example.com",
		DisplayName: "Sponsor",
		Kind:        principalpkg.KindPerson,
		Source:      principalpkg.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	if err := fake.StorePrincipal(sponsor); err != nil {
		t.Fatalf("StorePrincipal = %v, want nil", err)
	}

	return sponsor, connectCaller(sponsor.Subject, sponsor.DisplayName)
}

// TestConnectModelRefusesACallerWithoutTheAction proves that ConnectModel
// needs ActionServerManageAgent at the point of use: a caller without the
// action makes no write.
func TestConnectModelRefusesACallerWithoutTheAction(t *testing.T) {
	t.Parallel()

	fake := agenttest.NewFakeConnectStore()
	_, caller := connectSponsor(t, fake)

	log := &refusalLog{mu: sync.Mutex{}, entries: nil}
	svc := newConnectServiceWith(t, fake, fake, denyAuthorizer{}, log)

	err := svc.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: nil})
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("ConnectModel = %v, want ErrDenied", err)
	}

	if _, err := fake.PrincipalBySubject("dusty"); !errors.Is(err, principalpkg.ErrNotFound) {
		t.Fatalf("PrincipalBySubject(dusty) = %v, want ErrNotFound: no action means no write", err)
	}

	if len(fake.StoredEntries()) != 0 {
		t.Fatalf("StoredEntries = %d, want none: no action means no write", len(fake.StoredEntries()))
	}

	checkOneDenial(t, log, caller.Subject)
}

// agentOnlyAuthorizer allows ActionServerManageAgent on the installation and
// denies every other action, so its caller cannot manage the access of a
// namespace.
type agentOnlyAuthorizer struct{}

func (agentOnlyAuthorizer) Authorize(
	_ context.Context, _ identity.Principal, action identity.Action, obj identity.Object,
) error {
	if action == agent.ActionServerManageAgent && obj == identity.ServerObject() {
		return nil
	}

	return identity.ErrDenied
}

// TestConnectModelRefusesANamespaceTheCallerCannotManage proves that
// ConnectModel authorizes the manage-access action of each listed namespace
// at the point of use: a caller that holds ActionServerManageAgent only and
// lists a namespace it cannot manage makes no write, and the refusal writes
// one denied entry.
func TestConnectModelRefusesANamespaceTheCallerCannotManage(t *testing.T) {
	t.Parallel()

	fake := agenttest.NewFakeConnectStore()
	_, caller := connectSponsor(t, fake)

	ns := namespace.Name("connect-unmanaged")
	stored := namespace.Namespace{
		CreatedAt: time.UnixMilli(1).UTC(), ID: namespace.NewID(), Name: ns,
		PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false},
		FailoverVersion: 0,
	}
	if err := fake.StoreNamespace(stored); err != nil {
		t.Fatalf("StoreNamespace = %v, want nil", err)
	}

	log := &refusalLog{mu: sync.Mutex{}, entries: nil}
	store := &countingStore{FakeConnectStore: fake, calls: atomic.Int32{}}
	svc := newConnectServiceWith(t, fake, store, agentOnlyAuthorizer{}, log)

	err := svc.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: []namespace.Name{ns}})
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("ConnectModel = %v, want ErrDenied", err)
	}

	if got := store.calls.Load(); got != 0 {
		t.Fatalf("connect writes = %d, want 0: the service refuses before the store", got)
	}

	if _, err := fake.PrincipalBySubject("dusty"); !errors.Is(err, principalpkg.ErrNotFound) {
		t.Fatalf("PrincipalBySubject(dusty) = %v, want ErrNotFound", err)
	}

	checkOneDenial(t, log, caller.Subject)

	if got := log.list()[0].Action; got != string(identity.ActionNamespaceManageAccess) {
		t.Fatalf("refusal action = %q, want %q: the refused step checked the namespace action",
			got, identity.ActionNamespaceManageAccess)
	}

	if got, want := log.list()[0].Object, identity.NamespaceObject(ns).String(); got != want {
		t.Fatalf("refusal object = %q, want %q: the entry names the refused namespace", got, want)
	}
}

// TestConnectModelRefusesARepeatedNamespace proves that a namespace listed
// twice is refused before the store: the connect makes one ceiling grant for
// each namespace, so a repeat would store a second grant on the same object.
// The refusal makes no write and writes one denied entry with its cause.
func TestConnectModelRefusesARepeatedNamespace(t *testing.T) {
	t.Parallel()

	fake := agenttest.NewFakeConnectStore()
	_, caller := connectSponsor(t, fake)

	ns := namespace.Name("connect-repeated")
	stored := namespace.Namespace{
		CreatedAt: time.UnixMilli(1).UTC(), ID: namespace.NewID(), Name: ns,
		PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false},
		FailoverVersion: 0,
	}
	if err := fake.StoreNamespace(stored); err != nil {
		t.Fatalf("StoreNamespace = %v, want nil", err)
	}

	log := &refusalLog{mu: sync.Mutex{}, entries: nil}
	store := &countingStore{FakeConnectStore: fake, calls: atomic.Int32{}}
	svc := newConnectServiceWith(t, fake, store, allowAuthorizer{}, log)

	err := svc.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: []namespace.Name{ns, ns}})
	if !errors.Is(err, agent.ErrInvalid) {
		t.Fatalf("ConnectModel with a repeated namespace = %v, want ErrInvalid", err)
	}

	if got := store.calls.Load(); got != 0 {
		t.Fatalf("connect writes = %d, want 0: the service refuses before the store", got)
	}

	if _, err := fake.PrincipalBySubject("dusty"); !errors.Is(err, principalpkg.ErrNotFound) {
		t.Fatalf("PrincipalBySubject(dusty) = %v, want ErrNotFound", err)
	}

	checkOneDenial(t, log, caller.Subject)
	checkDenialCause(t, log, "a namespace is listed more than once")
}

// checkDenialCause reports when the first entry of log does not name cause.
func checkDenialCause(t *testing.T, log *refusalLog, cause string) {
	t.Helper()

	changes := log.list()[0].Changes
	if len(changes) != 1 || changes[0].Key != "cause" || changes[0].New != cause {
		t.Fatalf("refusal changes = %+v, want the cause %q", changes, cause)
	}
}

// checkOneDenial reports when log does not hold exactly one entry of a
// refused connect by subject.
func checkOneDenial(t *testing.T, log *refusalLog, subject string) {
	t.Helper()

	refusals := log.list()
	if len(refusals) != 1 {
		t.Fatalf("refusal entries = %d, want 1", len(refusals))
	}

	e := refusals[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != subject || e.Namespace != audit.ServerScope {
		t.Fatalf("refusal entry = %+v, want the outcome denied of %q in the scope @server", e, subject)
	}
}

// refusalRow is one row of the refusal table: the service, its caller, the
// input and the error of the refusal.
type refusalRow struct {
	svc     *agent.Service
	caller  identity.Principal
	in      agent.ConnectInput
	wantErr error
}

// refusalSetup returns the row of one refusal of the table.
type refusalSetup func(t *testing.T, log *refusalLog) refusalRow

// refusalCase is one named row of the refusal table, with the cause that
// its denied entry names.
type refusalCase struct {
	name  string
	cause string
	setup refusalSetup
}

// refusalCasesBeforeStore returns the rows of the refusals that the service
// makes before it reaches the store.
func refusalCasesBeforeStore() []refusalCase {
	return []refusalCase{
		{
			name:  "the sponsor cannot be read",
			cause: "the sponsor cannot be read",
			setup: func(t *testing.T, log *refusalLog) refusalRow {
				t.Helper()

				fake := agenttest.NewFakeConnectStore()
				svc := newConnectServiceParts(t, connectParts{
					store: fake, log: log,
					principals: connectPrincipals{fake: fake},
					namespaces: connectNamespaces{fake: fake},
					grants:     allowGrantChecks{},
				})

				return refusalRow{
					svc: svc, caller: connectCaller("missing@example.com", "Missing"),
					in:      agent.ConnectInput{Namespaces: nil},
					wantErr: principalpkg.ErrNotFound,
				}
			},
		},
		{
			name:  "the caller is not a person that is not disabled",
			cause: "the caller is not a person that is not disabled",
			setup: func(t *testing.T, log *refusalLog) refusalRow {
				t.Helper()

				source := agenttest.NewFakeConnectStore()
				sponsor, caller := connectSponsor(t, source)
				sponsor.Kind = principalpkg.KindService

				fake := agenttest.NewFakeConnectStore()
				if err := fake.StorePrincipal(sponsor); err != nil {
					t.Fatalf("StorePrincipal = %v, want nil", err)
				}

				svc := newConnectServiceParts(t, connectParts{
					store: fake, log: log,
					principals: connectPrincipals{fake: fake},
					namespaces: connectNamespaces{fake: fake},
					grants:     allowGrantChecks{},
				})

				return refusalRow{
					svc: svc, caller: caller, in: agent.ConnectInput{Namespaces: nil},
					wantErr: agent.ErrConnectSponsorInvalid,
				}
			},
		},
		{
			name:  "the agent record cannot be read",
			cause: "the agent record cannot be read",
			setup: func(t *testing.T, log *refusalLog) refusalRow {
				t.Helper()

				fake := agenttest.NewFakeConnectStore()
				_, caller := connectSponsor(t, fake)
				svc := newConnectServiceParts(t, connectParts{
					store: fake, log: log,
					principals: failingPrincipals{
						fake: fake, failSubject: principalpkg.AgentSubject, err: errAgentRecordRead,
					},
					namespaces: connectNamespaces{fake: fake},
					grants:     allowGrantChecks{},
				})

				return refusalRow{
					svc: svc, caller: caller, in: agent.ConnectInput{Namespaces: nil},
					wantErr: errAgentRecordRead,
				}
			},
		},
		{
			name:  "the namespace fences cannot be read",
			cause: "the namespace fences cannot be read",
			setup: func(t *testing.T, log *refusalLog) refusalRow {
				t.Helper()

				fake := agenttest.NewFakeConnectStore()
				_, caller := connectSponsor(t, fake)
				svc := newConnectServiceParts(t, connectParts{
					store: fake, log: log,
					principals: connectPrincipals{fake: fake},
					namespaces: connectNamespaces{fake: fake},
					grants:     allowGrantChecks{},
				})

				return refusalRow{
					svc: svc, caller: caller,
					in:      agent.ConnectInput{Namespaces: []namespace.Name{namespace.Name("connect-missing")}},
					wantErr: namespace.ErrNotFound,
				}
			},
		},
		{
			name:  "the agent record is not valid",
			cause: "the agent record is not valid",
			setup: func(t *testing.T, log *refusalLog) refusalRow {
				t.Helper()

				at := time.UnixMilli(1).UTC()
				fake := agenttest.NewFakeConnectStore()
				sponsor := principalpkg.Principal{
					CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "not-a-principal-id",
					Subject: "sponsor@example.com", DisplayName: "Sponsor", Kind: principalpkg.KindPerson,
					Source: principalpkg.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
				}
				if err := fake.StorePrincipal(sponsor); err != nil {
					t.Fatalf("StorePrincipal = %v, want nil", err)
				}

				svc := newConnectServiceParts(t, connectParts{
					store: fake, log: log,
					principals: connectPrincipals{fake: fake},
					namespaces: connectNamespaces{fake: fake},
					grants:     allowGrantChecks{},
				})

				return refusalRow{
					svc: svc, caller: connectCaller(sponsor.Subject, sponsor.DisplayName),
					in:      agent.ConnectInput{Namespaces: nil},
					wantErr: principalpkg.ErrInvalid,
				}
			},
		},
		{
			name:  "the connect write cannot be built",
			cause: "the connect write cannot be built",
			setup: func(t *testing.T, log *refusalLog) refusalRow {
				t.Helper()

				fake := agenttest.NewFakeConnectStore()
				_, caller := connectSponsor(t, fake)
				svc := newConnectServiceParts(t, connectParts{
					store: fake, log: log,
					principals: connectPrincipals{fake: fake},
					namespaces: connectNamespaces{fake: fake},
					grants:     failingGrantChecks{err: errGrantBuild},
				})

				return refusalRow{
					svc: svc, caller: caller, in: agent.ConnectInput{Namespaces: nil},
					wantErr: errGrantBuild,
				}
			},
		},
	}
}

// refusalCasesAtStore returns the rows of the refusals that the store makes.
func refusalCasesAtStore() []refusalCase {
	return []refusalCase{
		{
			name:  "the store refuses a ceiling grant",
			cause: "the store refused a ceiling grant",
			setup: func(t *testing.T, log *refusalLog) refusalRow {
				t.Helper()

				fake := agenttest.NewFakeConnectStore()
				_, caller := connectSponsor(t, fake)
				svc := newConnectServiceParts(t, connectParts{
					store: fake, log: log,
					principals: connectPrincipals{fake: fake},
					namespaces: connectNamespaces{fake: fake},
					grants:     refusingGrantChecks{},
				})

				return refusalRow{
					svc: svc, caller: caller, in: agent.ConnectInput{Namespaces: nil},
					wantErr: agent.ErrConnectGrantRefused,
				}
			},
		},
		{
			name:  "the store refuses a stale fence",
			cause: "the store refused a stale fence",
			setup: func(t *testing.T, log *refusalLog) refusalRow {
				t.Helper()

				ns := namespace.Name("connect-stale")
				directory := agenttest.NewFakeConnectStore()
				sponsor, caller := connectSponsor(t, directory)
				stored := namespace.Namespace{
					CreatedAt: time.UnixMilli(1).UTC(), ID: namespace.NewID(), Name: ns,
					PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false},
					FailoverVersion: 0,
				}
				if err := directory.StoreNamespace(stored); err != nil {
					t.Fatalf("StoreNamespace = %v, want nil", err)
				}

				fake := agenttest.NewFakeConnectStore()
				if err := fake.StorePrincipal(sponsor); err != nil {
					t.Fatalf("StorePrincipal = %v, want nil", err)
				}

				fake.SetNamespaceVersion(ns, 1)

				svc := newConnectServiceParts(t, connectParts{
					store: fake, log: log,
					principals: connectPrincipals{fake: directory},
					namespaces: connectNamespaces{fake: directory},
					grants:     allowGrantChecks{},
				})

				return refusalRow{
					svc: svc, caller: caller,
					in:      agent.ConnectInput{Namespaces: []namespace.Name{ns}},
					wantErr: agent.ErrConnectFenceStale,
				}
			},
		},
		{
			name:  "the store refuses the sponsor",
			cause: "the store refused the sponsor",
			setup: func(t *testing.T, log *refusalLog) refusalRow {
				t.Helper()

				directory := agenttest.NewFakeConnectStore()
				sponsor, caller := connectSponsor(t, directory)
				sponsor.DisabledAt = time.UnixMilli(1).UTC()

				fake := agenttest.NewFakeConnectStore()
				if err := fake.StorePrincipal(sponsor); err != nil {
					t.Fatalf("StorePrincipal = %v, want nil", err)
				}

				svc := newConnectServiceParts(t, connectParts{
					store: fake, log: log,
					principals: connectPrincipals{fake: directory},
					namespaces: connectNamespaces{fake: directory},
					grants:     allowGrantChecks{},
				})

				return refusalRow{
					svc: svc, caller: caller, in: agent.ConnectInput{Namespaces: nil},
					wantErr: agent.ErrConnectSponsorInvalid,
				}
			},
		},
		{
			name:  "the store cannot write",
			cause: "the store refused the connect write",
			setup: func(t *testing.T, log *refusalLog) refusalRow {
				t.Helper()

				fake := agenttest.NewFakeConnectStore()
				_, caller := connectSponsor(t, fake)
				svc := newConnectServiceParts(t, connectParts{
					store:      failingConnectStore{FakeConnectStore: fake, err: errStoreWrite},
					log:        log,
					principals: connectPrincipals{fake: fake},
					namespaces: connectNamespaces{fake: fake},
					grants:     allowGrantChecks{},
				})

				return refusalRow{
					svc: svc, caller: caller, in: agent.ConnectInput{Namespaces: nil},
					wantErr: errStoreWrite,
				}
			},
		},
	}
}

// TestConnectModelWritesOneDenialForEachRefusal sends each server-side
// refusal of ConnectModel through the service. Each row asserts exactly one
// audit entry of the outcome denied: the refusal changed nothing, and the
// caller still learns the cause.
func TestConnectModelWritesOneDenialForEachRefusal(t *testing.T) {
	t.Parallel()

	cases := slices.Concat(refusalCasesBeforeStore(), refusalCasesAtStore())

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			log := &refusalLog{mu: sync.Mutex{}, entries: nil}
			row := tc.setup(t, log)

			ctx := audit.WithChannel(t.Context(), audit.ChannelConsole)

			err := row.svc.ConnectModel(ctx, row.caller, row.in)
			if !errors.Is(err, row.wantErr) {
				t.Fatalf("ConnectModel = %v, want %v", err, row.wantErr)
			}

			checkOneDenial(t, log, row.caller.Subject)
			checkConsoleChannel(t, log.list())
			checkDenialCause(t, log, tc.cause)
		})
	}
}

// checkConsoleChannel checks that each entry has the channel of the context of
// the connect, which these tests set to the console.
func checkConsoleChannel(t *testing.T, entries []audit.Entry) {
	t.Helper()

	for i := range entries {
		if entries[i].Channel != audit.ChannelConsole {
			t.Fatalf("channel of %s = %q, want console", entries[i].Object, entries[i].Channel)
		}
	}
}

// errRefusalAppend is the error of a refusal log that cannot write.
var errRefusalAppend = errors.New("the refusal log cannot write")

// failingRefusalLog is a refusal log whose append always fails.
type failingRefusalLog struct{}

func (failingRefusalLog) AppendServer(context.Context, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errRefusalAppend
}

// TestConnectModelReturnsTheRefusalWhenItsAuditAppendFails makes the audit
// append of a refusal fail. The caller still gets the refusal, the append
// error joins it, and the store writes no row.
func TestConnectModelReturnsTheRefusalWhenItsAuditAppendFails(t *testing.T) {
	t.Parallel()

	fake := agenttest.NewFakeConnectStore()
	store := &countingStore{FakeConnectStore: fake, calls: atomic.Int32{}}

	svc := newConnectServiceParts(t, connectParts{
		store: store, log: failingRefusalLog{},
		principals: connectPrincipals{fake: fake},
		namespaces: connectNamespaces{fake: fake},
		grants:     allowGrantChecks{},
	})

	err := svc.ConnectModel(t.Context(), connectCaller("missing@example.com", "Missing"),
		agent.ConnectInput{Namespaces: nil})
	if !errors.Is(err, principalpkg.ErrNotFound) {
		t.Fatalf("ConnectModel = %v, want the refusal ErrNotFound", err)
	}

	if !errors.Is(err, errRefusalAppend) {
		t.Fatalf("ConnectModel = %v, want the audit append error joined", err)
	}

	if n := store.calls.Load(); n != 0 {
		t.Fatalf("store writes = %d, want 0", n)
	}
}

// checkSponsorRefusal fails t unless err is ErrConnectSponsorInvalid and
// principal.ErrAgentSponsorInvalid, which the API maps to
// agent.sponsor-invalid.
func checkSponsorRefusal(t *testing.T, name string, err error) {
	t.Helper()

	if !errors.Is(err, agent.ErrConnectSponsorInvalid) {
		t.Fatalf("ConnectModel of %s = %v, want ErrConnectSponsorInvalid", name, err)
	}

	if !errors.Is(err, principalpkg.ErrAgentSponsorInvalid) {
		t.Fatalf("ConnectModel of %s = %v, want principal.ErrAgentSponsorInvalid", name, err)
	}
}

// TestConnectModelRefusesASponsorThatIsNotAnActivePerson sends a caller that
// is a service principal, and one that is a disabled person, through
// ConnectModel. The service refuses each by itself, with one audit entry,
// and no write reaches the store.
func TestConnectModelRefusesASponsorThatIsNotAnActivePerson(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.November, 20, 11, 0, 0, 0, time.UTC)

	cases := []struct {
		name     string
		kind     principalpkg.Kind
		disabled time.Time
	}{
		{name: "a service principal", kind: principalpkg.KindService, disabled: time.Time{}},
		{name: "a disabled person", kind: principalpkg.KindPerson, disabled: at},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fake := agenttest.NewFakeConnectStore()
			_, caller := connectSponsor(t, fake)

			p, err := fake.PrincipalBySubject(caller.Subject)
			if err != nil {
				t.Fatalf("PrincipalBySubject = %v, want nil", err)
			}

			hostile := agenttest.NewFakeConnectStore()
			p.Kind, p.DisabledAt = tc.kind, tc.disabled

			if storeErr := hostile.StorePrincipal(p); storeErr != nil {
				t.Fatalf("StorePrincipal = %v, want nil", storeErr)
			}

			store := &countingStore{FakeConnectStore: hostile, calls: atomic.Int32{}}
			log := &refusalLog{mu: sync.Mutex{}, entries: nil}
			svc := newConnectServiceWith(t, hostile, store, allowAuthorizer{}, log)

			err = svc.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: nil})
			checkSponsorRefusal(t, tc.name, err)

			if n := store.calls.Load(); n != 0 {
				t.Fatalf("store writes = %d, want 0: the service refuses the caller by itself", n)
			}

			checkOneDenial(t, log, caller.Subject)
		})
	}
}

// TestConnectModelTakesCreatorFromTheCaller proves that the creator and
// the sponsor come from the authenticated caller, never from the request
// body: ConnectInput names no creator.
func TestConnectModelTakesCreatorFromTheCaller(t *testing.T) {
	t.Parallel()

	fake := agenttest.NewFakeConnectStore()
	sponsor, caller := connectSponsor(t, fake)

	svc := newConnectService(t, fake)

	if err := svc.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: nil}); err != nil {
		t.Fatalf("ConnectModel = %v, want nil", err)
	}

	record, sponsors, err := fake.StoredAgentRecord("prn-connect-test-1")
	if err != nil {
		t.Fatalf("StoredAgentRecord = %v, want nil", err)
	}

	if record.CreatorID != sponsor.ID {
		t.Fatalf("CreatorID = %q, want the caller %q", record.CreatorID, sponsor.ID)
	}

	if len(sponsors) != 1 || sponsors[0].SponsorID != sponsor.ID {
		t.Fatalf("sponsors = %+v, want the caller only", sponsors)
	}

	if sponsors[0].AddedBy != sponsor.ID {
		t.Fatalf("AddedBy = %q, want the caller %q", sponsors[0].AddedBy, sponsor.ID)
	}

	grants := fake.StoredGrants(access.Subject{Kind: access.SubjectPrincipal, ID: "prn-connect-test-1"})
	if len(grants) != 1 || grants[0].CreatedBy != caller.Subject {
		t.Fatalf("grants = %+v, want one grant of the caller", grants)
	}
}

// TestConnectModelRollsBackEveryWrite proves that a failing audit append at
// each step leaves no record, sponsor or grant: the port adapter owns the
// transaction.
func TestConnectModelRollsBackEveryWrite(t *testing.T) {
	t.Parallel()

	for _, step := range agenttest.FakeConnectStoreSteps() {
		t.Run(step, func(t *testing.T) {
			t.Parallel()

			checkConnectRollsBackAt(t, step)
		})
	}
}

// checkConnectRollsBackAt fails ConnectModel at one step of the fake store and
// fails the test when any record, sponsor, grant or entry stays.
func checkConnectRollsBackAt(t *testing.T, step string) {
	t.Helper()

	fake := agenttest.NewFakeConnectStore()
	_, caller := connectSponsor(t, fake)

	svc := newConnectService(t, fake)

	fake.SetFailStep(step)

	if err := svc.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: nil}); err == nil {
		t.Fatal("ConnectModel = nil, want the injected failure")
	}

	if _, err := fake.PrincipalBySubject("dusty"); !errors.Is(err, principalpkg.ErrNotFound) {
		t.Fatalf("PrincipalBySubject(dusty) = %v, want ErrNotFound: the write rolled back", err)
	}

	if _, _, err := fake.StoredAgentRecord("prn-connect-test-1"); !errors.Is(err, principalpkg.ErrNotFound) {
		t.Fatalf("StoredAgentRecord = %v, want ErrNotFound: the write rolled back", err)
	}

	grants := fake.StoredGrants(access.Subject{Kind: access.SubjectPrincipal, ID: "prn-connect-test-1"})
	if len(grants) != 0 {
		t.Fatalf("StoredGrants = %d, want none: the write rolled back", len(grants))
	}

	if len(fake.StoredEntries()) != 0 {
		t.Fatalf("StoredEntries = %d, want none: the write rolled back", len(fake.StoredEntries()))
	}
}

// TestConnectModelMakesNoSecondRecord proves that a second connect makes no
// second record, no second sponsor and no grant. The second connect sends no
// write to the store: the service stops it before the store's own mapping of
// a taken subject.
func TestConnectModelMakesNoSecondRecord(t *testing.T) {
	t.Parallel()

	fake := agenttest.NewFakeConnectStore()
	_, caller := connectSponsor(t, fake)

	store := &countingStore{FakeConnectStore: fake, calls: atomic.Int32{}}
	log := &refusalLog{mu: sync.Mutex{}, entries: nil}
	svc := newConnectServiceWith(t, fake, store, allowAuthorizer{}, log)

	if err := svc.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: nil}); err != nil {
		t.Fatalf("first ConnectModel = %v, want nil", err)
	}

	entries := len(fake.StoredEntries())

	if err := svc.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: nil}); err != nil {
		t.Fatalf("second ConnectModel = %v, want nil", err)
	}

	if n := store.calls.Load(); n != 1 {
		t.Fatalf("store writes = %d, want 1: the second connect sends no write", n)
	}

	record, sponsors, err := fake.StoredAgentRecord("prn-connect-test-1")
	if err != nil {
		t.Fatalf("StoredAgentRecord = %v, want nil", err)
	}

	if record.CreatorID == "" {
		t.Fatal("StoredAgentRecord has no creator after the second connect")
	}

	if len(sponsors) != 1 {
		t.Fatalf("sponsors = %d, want one: the second connect adds none", len(sponsors))
	}

	grants := fake.StoredGrants(access.Subject{Kind: access.SubjectPrincipal, ID: "prn-connect-test-1"})
	if len(grants) != 1 {
		t.Fatalf("grants = %d, want one: the second connect adds none", len(grants))
	}

	if len(fake.StoredEntries()) != entries {
		t.Fatalf("entries = %d, want %d: the second connect appends none", len(fake.StoredEntries()), entries)
	}

	assertOneNoOpEntry(t, log, "the agent record already exists, so the connect did nothing")
}

// assertOneNoOpEntry fails the test unless log holds exactly one entry, and
// that entry names cause.
func assertOneNoOpEntry(t *testing.T, log *refusalLog, cause string) {
	t.Helper()

	logged := log.list()
	if len(logged) != 1 {
		t.Fatalf("log entries = %d, want 1: the no-op connect names its reason", len(logged))
	}

	changes := logged[0].Changes
	if len(changes) != 1 || changes[0].New != cause {
		t.Fatalf("entry changes = %+v, want the cause %q", changes, cause)
	}
}

// racingPrincipals reads the principals of the fake, and finds the agent
// principal from the second read of the subject dusty on: another connect
// stores the agent principal between the two reads of the service.
type racingPrincipals struct {
	fake       *agenttest.FakeConnectStore
	agentReads *atomic.Int32
}

func (d racingPrincipals) GetPrincipalBySubject(
	_ context.Context, subject string,
) (principalpkg.Principal, error) {
	if subject == principalpkg.AgentSubject && d.agentReads.Add(1) > 1 {
		return principalpkg.Principal{
			CreatedAt: time.UnixMilli(1).UTC(), UpdatedAt: time.UnixMilli(1).UTC(), DisabledAt: time.Time{},
			ID: "prn-racing-agent", Subject: principalpkg.AgentSubject, DisplayName: principalpkg.AgentSubject,
			Kind: principalpkg.KindAgent, Source: principalpkg.SourceLocal, Namespace: "",
			GroupCount: 0, BreakGlass: false,
		}, nil
	}

	return d.fake.PrincipalBySubject(subject)
}

// TestConnectModelRecordsANoOpConnect proves that a connect that races
// another connect answers nil when its store finds the agent record and the
// agent principal is then stored. It writes no row, and appends one entry
// that names the reason.
func TestConnectModelRecordsANoOpConnect(t *testing.T) {
	t.Parallel()

	fake := agenttest.NewFakeConnectStore()
	_, caller := connectSponsor(t, fake)

	log := &refusalLog{mu: sync.Mutex{}, entries: nil}
	svc := newConnectServiceParts(t, connectParts{
		store:      failingConnectStore{FakeConnectStore: fake, err: agent.ErrConnectSubjectTaken},
		log:        log,
		principals: racingPrincipals{fake: fake, agentReads: &atomic.Int32{}},
		namespaces: connectNamespaces{fake: fake},
		grants:     allowGrantChecks{},
	})

	ctx := audit.WithChannel(t.Context(), audit.ChannelConsole)
	if err := svc.ConnectModel(ctx, caller, agent.ConnectInput{Namespaces: nil}); err != nil {
		t.Fatalf("ConnectModel = %v, want nil: the subject is taken", err)
	}

	if _, err := fake.PrincipalBySubject("dusty"); !errors.Is(err, principalpkg.ErrNotFound) {
		t.Fatalf("PrincipalBySubject(dusty) = %v, want ErrNotFound: the no-op connect writes nothing", err)
	}

	grants := fake.StoredGrants(access.Subject{Kind: access.SubjectPrincipal, ID: "prn-connect-test-1"})
	if len(grants) != 0 {
		t.Fatalf("StoredGrants = %d, want none: the no-op connect writes nothing", len(grants))
	}

	if len(fake.StoredEntries()) != 0 {
		t.Fatalf("StoredEntries = %d, want none: the no-op connect writes nothing", len(fake.StoredEntries()))
	}

	entries := log.list()
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1: the no-op connect names its reason", len(entries))
	}

	checkConsoleChannel(t, entries)

	e := entries[0]
	if e.Outcome != audit.OutcomeSuccess || e.Subject != caller.Subject || e.Namespace != audit.ServerScope {
		t.Fatalf("entry = %+v, want the outcome success of %q in the scope @server", e, caller.Subject)
	}

	if len(e.Changes) != 1 || e.Changes[0].Key != "cause" ||
		e.Changes[0].New != "the subject is taken, so the connect did nothing" {
		t.Fatalf("entry changes = %+v, want the cause that the subject is taken", e.Changes)
	}
}

// TestConnectModelRefusesAStoredRecordWithoutItsPrincipal makes the store
// find the agent record while no agent principal is stored. The connect
// does not answer nil, because no Dusty exists: it refuses, and appends one
// denied entry that names the cause.
func TestConnectModelRefusesAStoredRecordWithoutItsPrincipal(t *testing.T) {
	t.Parallel()

	fake := agenttest.NewFakeConnectStore()
	_, caller := connectSponsor(t, fake)

	log := &refusalLog{mu: sync.Mutex{}, entries: nil}
	svc := newConnectServiceParts(t, connectParts{
		store:      failingConnectStore{FakeConnectStore: fake, err: agent.ErrConnectSubjectTaken},
		log:        log,
		principals: connectPrincipals{fake: fake},
		namespaces: connectNamespaces{fake: fake},
		grants:     allowGrantChecks{},
	})

	err := svc.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: nil})
	if !errors.Is(err, agent.ErrConnectSubjectTaken) {
		t.Fatalf("ConnectModel = %v, want ErrConnectSubjectTaken: no agent principal is stored", err)
	}

	if len(fake.StoredEntries()) != 0 {
		t.Fatalf("StoredEntries = %d, want none: the refused connect writes nothing", len(fake.StoredEntries()))
	}

	entries := log.list()
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1: the refused connect names its cause", len(entries))
	}

	e := entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != caller.Subject || e.Namespace != audit.ServerScope {
		t.Fatalf("entry = %+v, want the outcome denied of %q in the scope @server", e, caller.Subject)
	}

	if len(e.Changes) != 1 || e.Changes[0].Key != "cause" ||
		e.Changes[0].New != "the agent record is stored without its principal" {
		t.Fatalf("entry changes = %+v, want the cause that the record has no principal", e.Changes)
	}
}

// TestConnectModelReturnsTheNoOpAppendError makes the audit append of a
// second connect fail. The connect returns the append error, so it never
// stays without its record, and the store gets no second write.
func TestConnectModelReturnsTheNoOpAppendError(t *testing.T) {
	t.Parallel()

	fake := agenttest.NewFakeConnectStore()
	_, caller := connectSponsor(t, fake)

	first := newConnectServiceWith(t, fake, fake, allowAuthorizer{}, &refusalLog{mu: sync.Mutex{}, entries: nil})
	if err := first.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: nil}); err != nil {
		t.Fatalf("first ConnectModel = %v, want nil", err)
	}

	store := &countingStore{FakeConnectStore: fake, calls: atomic.Int32{}}
	second := newConnectServiceWith(t, fake, store, allowAuthorizer{}, failingRefusalLog{})

	err := second.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: nil})
	if !errors.Is(err, errRefusalAppend) {
		t.Fatalf("second ConnectModel = %v, want the audit append error", err)
	}

	if n := store.calls.Load(); n != 0 {
		t.Fatalf("store writes = %d, want 0: the second connect sends no write", n)
	}
}

// TestNewServiceRefusesAMissingDependency drops each required port from the
// config and expects ErrMissingDependency, so no nil port reaches a call.
func TestNewServiceRefusesAMissingDependency(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		drop func(*agent.Config)
	}{
		{name: "store", drop: func(c *agent.Config) { c.Store = nil }},
		{name: "audit", drop: func(c *agent.Config) { c.Audit = nil }},
		{name: "principals", drop: func(c *agent.Config) { c.Principals = nil }},
		{name: "namespaces", drop: func(c *agent.Config) { c.Namespaces = nil }},
		{name: "authorizer", drop: func(c *agent.Config) { c.Authorizer = nil }},
		{name: "grants", drop: func(c *agent.Config) { c.Grants = nil }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fake := agenttest.NewFakeConnectStore()
			cfg := agent.Config{
				Store:      fake,
				Audit:      &refusalLog{mu: sync.Mutex{}, entries: nil},
				Principals: connectPrincipals{fake: fake},
				Namespaces: connectNamespaces{fake: fake},
				Authorizer: allowAuthorizer{},
				Grants:     allowGrantChecks{},
				Now:        nil,
				NewID:      nil,
			}
			tc.drop(&cfg)

			svc, err := agent.NewService(cfg)
			if !errors.Is(err, agent.ErrMissingDependency) {
				t.Fatalf("NewService without %s = %v, want ErrMissingDependency", tc.name, err)
			}

			if svc != nil {
				t.Fatalf("NewService without %s returned a service, want nil", tc.name)
			}
		})
	}
}

// TestConnectModelWritesOneEntryForEachWrite proves that each write has an
// entry with the actor, the object and the reason.
func TestConnectModelWritesOneEntryForEachWrite(t *testing.T) {
	t.Parallel()

	fake := agenttest.NewFakeConnectStore()
	_, caller := connectSponsor(t, fake)

	svc := newConnectService(t, fake)

	ctx := audit.WithChannel(t.Context(), audit.ChannelConsole)
	if err := svc.ConnectModel(ctx, caller, agent.ConnectInput{Namespaces: nil}); err != nil {
		t.Fatalf("ConnectModel = %v, want nil", err)
	}

	entries := fake.StoredEntries()
	if len(entries) != 4 {
		t.Fatalf("StoredEntries = %d, want 4: one for each write", len(entries))
	}

	checkConsoleChannel(t, entries)

	for _, e := range entries {
		if e.Subject != caller.Subject {
			t.Fatalf("entry subject = %q, want the actor %q", e.Subject, caller.Subject)
		}

		if e.Object == "" {
			t.Fatal("an entry names no object")
		}
	}
}

func TestConnectModelNamesTheActionOfEachEntry(t *testing.T) {
	t.Parallel()

	fake := agenttest.NewFakeConnectStore()
	_, caller := connectSponsor(t, fake)

	ns := namespace.Name("connect-action")
	stored := namespace.Namespace{
		CreatedAt: time.UnixMilli(1).UTC(), ID: namespace.NewID(), Name: ns,
		PrimaryInstallation: "", Overrides: namespace.Overrides{Forced: false, Unlocked: false},
		FailoverVersion: 0,
	}
	if err := fake.StoreNamespace(stored); err != nil {
		t.Fatalf("StoreNamespace = %v, want nil", err)
	}

	svc := newConnectService(t, fake)

	err := svc.ConnectModel(t.Context(), caller, agent.ConnectInput{Namespaces: []namespace.Name{ns}})
	if err != nil {
		t.Fatalf("ConnectModel = %v, want nil", err)
	}

	entries := fake.StoredEntries()
	if len(entries) != 5 {
		t.Fatalf("StoredEntries = %d, want 5: one for each write", len(entries))
	}

	inNamespace := 0

	for _, e := range entries {
		want := string(agent.ActionServerManageAgent)
		if e.Namespace == ns {
			want = string(identity.ActionNamespaceManageAccess)
			inNamespace++
		}

		if e.Action != want {
			t.Fatalf("entry on %q in %q: action = %q, want %q", e.Object, e.Namespace, e.Action, want)
		}
	}

	if inNamespace != 1 {
		t.Fatalf("entries in %q = %d, want 1: the ceiling grant", ns, inNamespace)
	}

	grants := fake.StoredGrants(access.Subject{Kind: access.SubjectPrincipal, ID: "prn-connect-test-1"})
	if len(grants) != 2 {
		t.Fatalf("StoredGrants = %d, want 2: the installation grant and the namespace grant", len(grants))
	}

	if grants[0].ID == grants[1].ID {
		t.Fatalf("grant IDs = %q and %q, want two IDs", grants[0].ID, grants[1].ID)
	}
}
