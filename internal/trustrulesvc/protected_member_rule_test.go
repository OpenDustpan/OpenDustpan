package trustrulesvc_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/trustrulesvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/trustrule"
)

// issueRefusal is a refusal of the check in the write transaction that
// names one missing action.
func issueRefusal() error {
	return &reachRefusalError{
		missing: []access.HeldAction{{Action: identity.ActionServerBackup, Object: identity.ServerObject()}},
		cause:   identity.ErrDenied,
	}
}

// issueCase is one refusal of the check in the write transaction and the
// check of the answer.
type issueCase struct {
	name  string
	err   error
	check func(t *testing.T, err error)
}

// issueCases are the refusals of the check in the write transaction: a
// refusal that names missing actions, a denied action, and a read that
// fails.
func issueCases() []issueCase {
	return []issueCase{
		{"missing actions", issueRefusal(), func(t *testing.T, err error) {
			t.Helper()

			if refused, ok := errors.AsType[access.ReachRefusal](err); !ok || len(refused.MissingActions()) != 1 {
				t.Fatalf("write = %v, want the reach refusal", err)
			}
		}},
		{"denied action", identity.ErrDenied, func(t *testing.T, err error) {
			t.Helper()

			if !errors.Is(err, trustrulesvc.ErrManageTokensDenied) || !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("write = %v, want ErrManageTokensDenied", err)
			}
		}},
		{"read fails", errStoreUnavailable, func(t *testing.T, err error) {
			t.Helper()

			if !errors.Is(err, trustrulesvc.ErrReachUnchecked) || !errors.Is(err, errStoreUnavailable) {
				t.Fatalf("write = %v, want ErrReachUnchecked", err)
			}
		}},
	}
}

// checkOneIssue fails the test unless the check in the write ran once, for
// ada and prn-worker.
func checkOneIssue(t *testing.T, reach *fakeReach) {
	t.Helper()

	if len(reach.issued) != 1 || reach.issued[0] != "ada prn-worker" {
		t.Fatalf("issue checks = %v, want one for ada and prn-worker", reach.issued)
	}
}

// TestRuleWriteRunsTheIssueCheck makes the check of the store refuse, as
// if each check before the write had passed. Each refusal reaches the
// caller with its kind, and the store keeps nothing.
func TestRuleWriteRunsTheIssueCheck(t *testing.T) {
	t.Parallel()

	for _, tc := range issueCases() {
		t.Run("create "+tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.reach.issueErr = tc.err

			_, err := f.svc.Create(freshSessionContext(t), person(), emptyEntry(), "acme", input())
			tc.check(t, err)

			if len(f.store.created) != 0 || len(f.store.entries) != 0 {
				t.Fatal("the refused create reached the store")
			}

			checkOneIssue(t, f.reach)
		})

		t.Run("update "+tc.name, func(t *testing.T) {
			t.Parallel()

			stored := seededRule()
			f := updateRefusalFixture(t, stored, nil)
			f.reach.issueErr = tc.err

			_, err := f.svc.Update(freshSessionContext(t), person(), emptyEntry(), "acme",
				renameInput(stored.ID, "deploy-2", 1))
			tc.check(t, err)

			if len(f.store.created) != 0 {
				t.Fatal("the refused update reached the store")
			}

			checkOneIssue(t, f.reach)
		})
	}
}

// protectedRuleEnv is a trust rule service over the real SQLite store and
// the real token service, with a person that holds the token role on two
// service principals of acme alone.
type protectedRuleEnv struct {
	t        *testing.T
	store    *sqlite.Store
	svc      *trustrulesvc.Service
	group    string
	worker   string
	other    string
	beforeFn atomic.Pointer[func()]

	mu      sync.Mutex
	members map[string]bool
}

// memberOf reports whether the principal id is a planted member of the
// group of the environment.
func (e *protectedRuleEnv) memberOf(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.members[id]
}

// withGroup returns subjects with the group of the environment added when
// the principal of subjects is a planted member.
func (e *protectedRuleEnv) withGroup(subjects []access.Subject) []access.Subject {
	for _, s := range subjects {
		if s.Kind == access.SubjectPrincipal && e.memberOf(s.ID) {
			return append(subjects, access.Subject{Kind: access.SubjectGroup, ID: e.group})
		}
	}

	return subjects
}

// plantedCallers is the caller port of the reach before the write. It
// answers the planted memberships with the stored ones.
type plantedCallers struct {
	*sqlite.Store

	env *protectedRuleEnv
}

func (c plantedCallers) SubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	subjects, err := c.Store.SubjectsOf(ctx, subject)
	if err != nil {
		return nil, err
	}

	return c.env.withGroup(subjects), nil
}

// plantedReads are the reads of a write transaction with the planted
// memberships.
type plantedReads struct {
	access.ReachReads

	env *protectedRuleEnv
}

func (r plantedReads) SubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	subjects, err := r.ReachReads.SubjectsOf(ctx, subject)
	if err != nil {
		return nil, err
	}

	return r.env.withGroup(subjects), nil
}

// plantedRuleStore is the trust rule store of SQLite. It gives the check of
// a write the reads of its transaction with the planted memberships.
type plantedRuleStore struct {
	sqlite.TrustRules

	env *protectedRuleEnv
}

func (s plantedRuleStore) Create(ctx context.Context, r trustrule.Rule, w trustrule.Write) error {
	w.Check = s.planted(w.Check)

	return s.TrustRules.Create(ctx, r, w)
}

func (s plantedRuleStore) Update(
	ctx context.Context, ns namespace.Name, r trustrule.Rule, w trustrule.Write,
) (trustrule.Rule, error) {
	w.Check = s.planted(w.Check)

	return s.TrustRules.Update(ctx, ns, r, w)
}

// planted gives check the reads of the transaction with the planted
// memberships.
func (s plantedRuleStore) planted(check accesstoken.IssueCheck) accesstoken.IssueCheck {
	return func(ctx context.Context, r access.ReachReads) error {
		return check(ctx, plantedReads{ReachReads: r, env: s.env})
	}
}

// lateRulePrincipals is the principal port of the trust rule service. It
// runs the hook of the environment once, on the last read before the store
// write of a create or an update.
type lateRulePrincipals struct {
	*sqlite.Store

	env *protectedRuleEnv
}

func (p lateRulePrincipals) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if hook := p.env.beforeFn.Swap(nil); hook != nil {
		(*hook)()
	}

	return p.Store.GetPrincipal(ctx, id)
}

func newProtectedRuleEnv(t *testing.T) *protectedRuleEnv {
	t.Helper()

	s, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	e := &protectedRuleEnv{
		t: t, store: s, svc: nil, group: "", worker: "", other: "", beforeFn: atomic.Pointer[func()]{},
		mu: sync.Mutex{}, members: map[string]bool{},
	}
	ctx := t.Context()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: exchangeNow(), Name: "acme", PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if createErr := s.CreateNamespace(ctx, ns); createErr != nil {
		t.Fatalf("create namespace: %v", createErr)
	}

	e.worker = e.namespacePrincipal("prn-acme-worker")
	e.other = e.namespacePrincipal("prn-acme-other")
	e.person("ada")

	e.grant("grt-ns", "prn-ada", access.RoleAdmin, identity.NamespaceObject("acme"))
	e.grant("grt-worker", "prn-ada", access.RoleTokenManager, identity.PrincipalObject(e.worker))
	e.grant("grt-other", "prn-ada", access.RoleTokenManager, identity.PrincipalObject(e.other))

	e.group = "grp-operators"
	grp := principal.Group{
		CreatedAt: exchangeNow(), UpdatedAt: exchangeNow(), ID: e.group, Name: "operators", Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if groupErr := s.CreateGroup(ctx, grp, storetest.ServerChange(exchangeNow(), "group:"+e.group)); groupErr != nil {
		t.Fatalf("create group: %v", groupErr)
	}

	e.grantGroup("grt-operators", access.RoleInstallationOperator, identity.ServerObject())

	reach := access.ReachConfig{
		Settings: access.FixedSettings(true),
		Grants:   s, Roles: s, Callers: plantedCallers{Store: s, env: e}, Principals: s, Collections: nil, Units: s,
		Now: nil,
	}

	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Now: nil, Store: s, Callers: s, Collections: nil, Units: s, Principals: s,
	})
	if err != nil {
		t.Fatalf("authorizer: %v", err)
	}

	tokens, err := accesstoken.NewService(accesstoken.Config{
		Makers: nil, Reach: reach, Store: s, Principals: s, Audit: s, Guard: noFreshStepGuard(t),
		Authorizer: authz, TempAdmins: nil, Logger: nil, Now: exchangeNow, NewID: nil,
	})
	if err != nil {
		t.Fatalf("token service: %v", err)
	}

	namespaces, err := namespace.NewService(namespace.Config{Store: s, Now: nil, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	e.svc, err = trustrulesvc.NewService(trustrulesvc.Config{
		Store: plantedRuleStore{TrustRules: s.TrustRules(), env: e}, Bundles: nil, Namespaces: namespaces,
		Principals: lateRulePrincipals{Store: s, env: e}, Sessions: nil, Authorizer: authz, Reach: tokens,
		InstallationURLs: []string{"https://dustpan.example.com"}, OwnIssuer: nil, CheckURL: nil, Now: exchangeNow,
	})
	if err != nil {
		t.Fatalf("trust rule service: %v", err)
	}

	return e
}

// namespacePrincipal stores a service principal of acme.
func (e *protectedRuleEnv) namespacePrincipal(id string) string {
	e.t.Helper()

	p := principaltest.AsNamespaceService(principal.Principal{
		CreatedAt: exchangeNow(), UpdatedAt: exchangeNow(), DisabledAt: time.Time{}, ID: id, Subject: id,
		DisplayName: id, Kind: principal.KindService, Source: principal.SourceLocal, Namespace: "acme",
		GroupCount: 0, BreakGlass: false,
	})

	n, err := e.store.GetNamespace(e.t.Context(), "acme")
	if err != nil {
		e.t.Fatalf("read namespace: %v", err)
	}

	entry := mtlsTestEntry("acme", "server:manage-principals", "")
	entry.Object = principal.Ref(id)

	if err := e.store.CreateNamespacePrincipal(e.t.Context(), p, n.Fence(), entry); err != nil {
		e.t.Fatalf("create principal: %v", err)
	}

	return id
}

// person stores a person of the installation with the subject.
func (e *protectedRuleEnv) person(subject string) {
	e.t.Helper()

	id := "prn-" + subject
	p := principal.Principal{
		CreatedAt: exchangeNow(), UpdatedAt: exchangeNow(), DisabledAt: time.Time{}, ID: id, Subject: subject,
		DisplayName: subject, Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "",
		GroupCount: 0, BreakGlass: false,
	}

	change := storetest.ServerChange(exchangeNow(), principal.Ref(id))
	if err := e.store.CreatePrincipal(e.t.Context(), p, change); err != nil {
		e.t.Fatalf("create person: %v", err)
	}
}

// grant stores a grant of role on obj to the principal id.
func (e *protectedRuleEnv) grant(gid, id, role string, obj identity.Object) {
	e.t.Helper()

	e.writeGrant(gid, access.Subject{Kind: access.SubjectPrincipal, ID: id}, role, obj)
}

// grantGroup stores a grant of role on obj to the group of the environment.
func (e *protectedRuleEnv) grantGroup(gid, role string, obj identity.Object) {
	e.t.Helper()

	e.writeGrant(gid, access.Subject{Kind: access.SubjectGroup, ID: e.group}, role, obj)
}

func (e *protectedRuleEnv) writeGrant(gid string, subject access.Subject, role string, obj identity.Object) {
	e.t.Helper()

	g := access.Grant{
		ExpiresAt: nil, CreatedAt: exchangeNow(), Condition: nil, Object: obj, ID: gid, Role: role,
		CreatedBy: "admin", Subject: subject,
	}

	fence, entry := storetest.GrantWrite(e.t, e.store, obj, exchangeNow(), access.GrantRef(g))
	if err := e.store.CreateGrant(e.t.Context(), g, fence, entry, nil); err != nil {
		e.t.Fatalf("grant %s: %v", gid, err)
	}
}

// join makes the principal id a member of the group of the environment.
// The principal service and the store refuse a principal of a namespace as
// a member, so no API can add the row. A restored backup or a row of
// another version can still hold one, so the checks of a rule must not rely
// on that refusal: the reads plant the membership in place of such a row.
func (e *protectedRuleEnv) join(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.members[id] = true
}

// later runs fn on the last principal read before the store write.
func (e *protectedRuleEnv) later(fn func()) {
	e.beforeFn.Store(&fn)
}

// rules returns the rules of acme in the store.
func (e *protectedRuleEnv) rules() []trustrule.Rule {
	e.t.Helper()

	rules, err := e.store.TrustRules().List(e.t.Context(), "acme")
	if err != nil {
		e.t.Fatalf("list rules: %v", err)
	}

	return rules
}

// ada is the caller of the cases: a person that signed in to the console.
func ada() identity.Principal {
	p := person()
	p.Subject, p.DisplayName = "ada", "ada"

	return p
}

// checkProtectedRefusal checks that err refuses the write for the group of
// e with the missing operator action.
func checkProtectedRefusal(t *testing.T, e *protectedRuleEnv, err error) {
	t.Helper()

	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, accesstoken.ErrReachExceeded) {
		t.Fatalf("write = %v, want a reach refusal", err)
	}

	refused, ok := errors.AsType[access.ReachRefusal](err)
	if !ok || len(refused.MissingActions()) == 0 {
		t.Fatalf("write = %v, want missing actions", err)
	}

	if !strings.Contains(err.Error(), e.group) || !strings.Contains(err.Error(), "server:backup") {
		t.Fatalf("refusal %q does not name the group and server:backup", err)
	}
}

// TestProtectedMemberTrustRule proves that a holder of
// principal:manage-tokens on a service principal alone cannot make or
// change a trust rule for it when the principal is in a protected group,
// on the real stores: the check before the write and the check in the
// write transaction each refuse it.
func TestProtectedMemberTrustRule(t *testing.T) {
	t.Parallel()

	in := input()

	t.Run("no protected group", func(t *testing.T) {
		t.Parallel()

		e := newProtectedRuleEnv(t)
		in := in
		in.PrincipalID = e.worker

		if _, err := e.svc.Create(freshSessionContext(t), ada(), emptyEntry(), "acme", in); err != nil {
			t.Fatalf("create = %v, want no error", err)
		}
	})

	t.Run("member before the create", func(t *testing.T) {
		t.Parallel()

		e := newProtectedRuleEnv(t)
		e.join(e.worker)
		in := in
		in.PrincipalID = e.worker

		_, err := e.svc.Create(freshSessionContext(t), ada(), emptyEntry(), "acme", in)
		checkProtectedRefusal(t, e, err)

		if got := e.rules(); len(got) != 0 {
			t.Fatalf("rules = %+v, want none", got)
		}
	})

	t.Run("member added before the write of a create", func(t *testing.T) {
		t.Parallel()

		e := newProtectedRuleEnv(t)
		in := in
		in.PrincipalID = e.worker
		e.later(func() { e.join(e.worker) })

		_, err := e.svc.Create(freshSessionContext(t), ada(), emptyEntry(), "acme", in)
		checkProtectedRefusal(t, e, err)

		if got := e.rules(); len(got) != 0 {
			t.Fatalf("rules = %+v, want none", got)
		}
	})

	t.Run("update names a member", func(t *testing.T) {
		t.Parallel()

		checkUpdateRefused(t, func(e *protectedRuleEnv) { e.join(e.other) })
	})

	t.Run("member added before the write of an update", func(t *testing.T) {
		t.Parallel()

		checkUpdateRefused(t, func(e *protectedRuleEnv) { e.later(func() { e.join(e.other) }) })
	})
}

// checkUpdateRefused points a stored rule at another principal of acme that
// join makes a member of the protected group: before the update, or after
// the checks before the write. The update is refused, and the stored rule
// does not change.
func checkUpdateRefused(t *testing.T, join func(e *protectedRuleEnv)) {
	t.Helper()

	e := newProtectedRuleEnv(t)
	in := input()
	in.PrincipalID = e.worker

	stored, err := e.svc.Create(freshSessionContext(t), ada(), emptyEntry(), "acme", in)
	if err != nil {
		t.Fatalf("create = %v", err)
	}

	join(e)

	up := renameInput(stored.ID, "", stored.Revision)
	up.PrincipalID = e.other

	_, err = e.svc.Update(freshSessionContext(t), ada(), emptyEntry(), "acme", up)
	checkProtectedRefusal(t, e, err)

	if got := e.rules(); len(got) != 1 || got[0].PrincipalID != e.worker || got[0].Revision != stored.Revision {
		t.Fatalf("rules = %+v, want the stored rule unchanged", got)
	}
}
