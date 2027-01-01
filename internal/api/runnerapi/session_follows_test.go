package runnerapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/noprofiles"
	"opendustpan.org/opendustpan/internal/triggersvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/jobgate"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/jobstarter"
)

type followsStore interface {
	namespace.Store
	accesstoken.Store
	Triggers() trigger.Store
	principal.Store
	access.Store
	access.Callers
	audit.Store
	jobgate.Snapshotter
}

// followsAccess resolves the run-as principal and checks its real grants, as the
// server does.
type followsAccess struct {
	PrincipalReads
	identity.Authorizer
}

// PrincipalReads is the read of one principal by its stable ID.
type PrincipalReads interface {
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
}

// Supply one follower and a final version without starting a background dispatcher.
type followsPlan struct {
	trigger.Store

	finalReads  int
	dispatch    trigger.Dispatcher
	actorReads  int
	sourceReads int
	row         trigger.Trigger
	records     followsStore
	pool        string
	units       map[graph.Unit]identity.Object
}

func (p *followsPlan) Followers(ctx context.Context, u graph.Unit) ([]trigger.Trigger, error) {
	return p.Store.Followers(ctx, u)
}

func (p *followsPlan) Get(_ context.Context, ns namespace.Name, id trigger.ID) (trigger.Trigger, error) {
	if ns != p.row.Unit.Namespace || id != p.row.ID {
		return trigger.Trigger{}, trigger.ErrNotFound
	}
	return p.row, nil
}

func (p *followsPlan) LastFinal(_ context.Context, u graph.Unit) (string, bool, error) {
	p.finalReads++
	return "final-1", u == p.row.Source, nil
}

func (p *followsPlan) Object(_ context.Context, u graph.Unit) (identity.Object, error) {
	if u == p.row.Source {
		p.sourceReads++
	}
	obj, ok := p.units[u]
	if !ok {
		return identity.Object{}, trigger.ErrUnitGone
	}
	return obj, nil
}

func (p *followsPlan) Find(_ context.Context, ns namespace.Name, id string) (graph.Unit, error) {
	for u := range p.units {
		if u.ID == id && u.Namespace == ns {
			return u, nil
		}
	}
	return graph.Unit{}, trigger.ErrUnitGone
}

func (p *followsPlan) Unit(_ context.Context, obj identity.Object) (identity.Object, error) {
	for key := range p.units {
		unit := p.units[key]
		if unit.String() == obj.String() {
			return unit, nil
		}
	}
	return identity.Object{}, job.ErrNotFound
}

func (p *followsPlan) UnitByID(ctx context.Context, ns namespace.Name, id string) (identity.Object, error) {
	u, err := p.Find(ctx, ns, id)
	if err != nil {
		return identity.Object{}, job.ErrNotFound
	}
	return p.Object(ctx, u)
}

func (p *followsPlan) Fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error) {
	n, err := p.records.GetNamespace(ctx, ns)
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("read namespace: %w", err)
	}
	return n.Fence(), nil
}

// The two workspaces are outside collections.
func (*followsPlan) Collection(context.Context, identity.Object) (collection.Name, error) {
	return "", gate.ErrNotFound
}

func (p *followsPlan) Plan(_ context.Context, unit identity.Object, req *job.StartRequest) (job.Spec, error) {
	var spec job.Spec
	spec.Unit, spec.Executor, spec.Operation = unit, req.Executor, req.Operation
	spec.Pool = p.pool
	spec.Location = job.Location{
		Connection: "github",
		Repository: "acme/infra",
		Ref:        "main",
		Directory:  "network",
		Revision:   "0123456789abcdef0123456789abcdef01234567",
	}
	var step job.Step
	step.Name, step.Role, step.Phase, step.Args = "plan", job.RoleTool, job.PhasePlan, []string{"tofu", "plan"}
	spec.Steps = []job.Step{step}
	return spec, nil
}

func followsNow() time.Time { return time.UnixMilli(1700000000000).UTC() }

func (p *followsPlan) wire(t *testing.T, e *env, auth identity.Authorizer, mode string) {
	t.Helper()
	executor, err := runner.NewExecutor(e.store.runners)
	if err != nil {
		t.Fatal(err)
	}
	decider, err := jobgate.New(jobgate.Config{Config: p.records, Members: p})
	if err != nil {
		t.Fatal(err)
	}
	var cfg job.ServiceConfig
	freezes, ok := e.store.jobs.(job.FreezeStore)
	if !ok {
		t.Fatal("missing freeze store")
	}
	cfg.Freezes = freezes
	cfg.Store, cfg.Units, cfg.Planner, cfg.Decider = e.store.jobs, p, p, decider
	cfg.Executors, cfg.Authorizer, cfg.Gates = []job.Executor{executor}, auth, jobtest.NoGates{}
	cfg.Fences, cfg.Denials, cfg.Principals = p, p.records, dustpan.NewJobApprovalReaders(p.records).Principals
	cfg.SourceLimit = job.NewSourceLimit()
	cfg.FreshAccess = access.WithRequestCache
	cfg.Profiles = noprofiles.Port{}
	cfg.Now, cfg.Log = followsNow, slog.New(slog.DiscardHandler)
	jobs, err := job.NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	starter, err := jobstarter.New(jobs, p)
	if err != nil {
		t.Fatal(err)
	}
	check, err := trigger.NewSaverCheck(
		trigger.SaverCheckConfig{Resolver: triggersvc.SaverRecords{Records: p.records}, Authorizer: auth, Units: p},
	)
	if err != nil {
		t.Fatal(err)
	}
	cfgDispatch := trigger.DispatcherConfig{
		Follows: followsAccess{PrincipalReads: p.records, Authorizer: auth}, Store: p,
		Starter:  starter,
		Savers:   check,
		Units:    p,
		Audit:    p.records,
		Fences:   p,
		Versions: p,
		Now:      followsNow,
	}
	if mode == "unwired" {
		cfgDispatch.Follows = nil
	}
	d, err := trigger.NewDispatcher(cfgDispatch)
	if err != nil {
		t.Fatal(err)
	}
	p.dispatch = d
	p.save(t, auth, check, mode)
}

func followsUnit(obj identity.Object) graph.Unit {
	return graph.Unit{Namespace: obj.Namespace(), Tool: obj.Tool(), ID: obj.UnitID()}
}

// maintainerWithoutRunPlan stores a custom role with the actions of
// maintainer except unit:run-plan, and returns its ID.
func maintainerWithoutRunPlan(t *testing.T, st followsStore) string {
	t.Helper()

	maintainer, ok := access.BuiltInRole(access.RoleMaintainer)
	if !ok {
		t.Fatal("no built-in maintainer role")
	}

	actions := slices.DeleteFunc(slices.Clone(maintainer.Actions), func(a identity.Action) bool {
		return a == identity.ActionUnitRunPlan
	})

	role := access.Role{
		CreatedAt: followsNow(), UpdatedAt: followsNow(),
		ID: "rol-maintainer-no-plan", Name: "maintainer-no-plan", Description: "",
		Actions: actions, BuiltIn: false,
	}
	if err := st.CreateRole(t.Context(), role, storetest.ServerChange(followsNow(), "role:"+role.ID)); err != nil {
		t.Fatalf("create role: %v", err)
	}

	return role.ID
}

func newFollowsPlan(t *testing.T, e *env, st followsStore, pool string) *followsPlan {
	t.Helper()
	target := unitOf(t, e.store, e.fence, "network")
	source := unitOf(t, e.store, e.fence, "base")
	saver := newStarter(t, e.store, "ada")
	obj := identity.NamespaceObject(e.fence.Namespace)
	// The saver holds the actions of maintainer through a custom role that
	// leaves out unit:run-plan, and unit:run-plan through planner only. So the
	// revoke of planner alone takes the start action away.
	noPlan := maintainerWithoutRunPlan(t, st)
	fence, entry := storetest.GrantWrite(t, st, obj, followsNow(), "grant:test")
	for _, role := range []string{noPlan, access.RolePlanner} {
		grant := access.Grant{
			ID:        "grt-" + role,
			Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: saver.ID},
			Role:      role,
			Object:    obj,
			CreatedBy: "admin",
			CreatedAt: followsNow(),
			ExpiresAt: nil,
			Condition: nil,
		}
		if err := st.CreateGrant(t.Context(), grant, fence, entry, nil); err != nil {
			t.Fatal(err)
		}
	}
	var row trigger.Trigger
	row.ID, row.Kind, row.Enabled = "trg-follows", trigger.KindFollows, true
	row.Unit, row.Source = followsUnit(target), followsUnit(source)
	row.LastSaver, row.LastSaverID = saver.Subject, saver.ID
	return &followsPlan{
		finalReads: 0, Store: st.Triggers(),
		dispatch:   nil,
		actorReads: 0, sourceReads: 0,
		row:     row,
		records: st,
		pool:    pool,
		units:   map[graph.Unit]identity.Object{row.Unit: target, row.Source: source},
	}
}

func (p *followsPlan) start(t *testing.T, e *env, mode string) job.ID {
	t.Helper()
	if mode == "manual" {
		// Resolve the person for the start only. Authentication below uses the issued secret.
		rec, err := (triggersvc.SaverRecords{Records: p.records}).Saver(t.Context(), p.row.LastSaver)
		if err != nil {
			t.Fatal(err)
		}
		var actor job.Actor
		actor.Principal = rec.Principal
		var req trigger.ManualRequest
		req.Namespace, req.Trigger, req.Now, req.Reason = p.row.Unit.Namespace, p.row.ID, followsNow(), "control"
		id, err := p.dispatch.Manual(t.Context(), actor, req)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// A restored job can still reach the credentials route.
	return dispatchPlanFixture(
		t,
		e,
		credentialsJob{pool: p.pool, unit: p.units[p.row.Unit], starterID: "", timeout: 0},
		&job.TriggerRef{ID: string(p.row.ID), Saver: p.row.LastSaver},
	).ID
}

// Count calls at both sides of the issuer. The manual control must reach both.
type starterProbe struct {
	jobtoken.Store
	runnerapi.StarterRecords

	reads  atomic.Int32
	issues atomic.Int32
}

func (s *starterProbe) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	s.reads.Add(1)
	return s.StarterRecords.GetPrincipal(ctx, id)
}

func (s *starterProbe) Issue(ctx context.Context, tok jobtoken.Token, f namespace.Fence, e audit.Entry) error {
	s.issues.Add(1)
	return s.Store.Issue(ctx, tok, f, e)
}

// TestSessionCredentialsFollows checks manual starts, automatic refusals and restored plans.
// Only the manual starter has a principal record. The saver never supplies
// the identity of the automatic job.
func TestSessionCredentialsFollows(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		for _, mode := range []string{"restored", "manual", "revoked", "stale saver", "missing", "disabled", "unwired", "bound"} {
			t.Run(b.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				testFollowsCredentials(t, b, mode)
			})
		}
	}
}

type followsSession struct {
	*env

	st     followsStore
	auth   *access.Authorizer
	tokens *jobtoken.Service
	probe  *starterProbe
}

func newFollowsSession(t *testing.T, b backend) *followsSession {
	t.Helper()
	var st followsStore
	var auth *access.Authorizer
	var tokens *jobtoken.Service
	var probe starterProbe
	e := newEnvServing(t, b.open, func(s stores, o *serveOptions) {
		var ok bool
		st, ok = s.namespaces.(followsStore)
		if !ok {
			t.Fatal("missing stores")
		}
		var err error
		auth, err = access.NewAuthorizer(
			access.AuthorizerConfig{
				Store:       st,
				Callers:     st,
				Principals:  st,
				Units:       nil,
				Collections: nil,
				Now:         followsNow,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		o.authz, o.jobs = auth, s.jobs
		o.claimer = job.NewClaimer(
			s.jobs,
			s.operations,
			s.namespaces,
			jobtest.NoGates{},
			readsStarters(s),
			job.WithRevisionCheck(testRevisions{}),
		)
		o.mutate = func(cfg *runnerapi.Config) {
			if cfg.Now == nil {
				t.Fatal("missing runner clock")
			}
			probe.Store = s.jobtokens
			tokens = jobtoken.NewService(&probe, cfg.Now)
			probe.StarterRecords = st
			cfg.JobTokens, cfg.Starters, cfg.Audit = tokens, &probe, st
		}
	})
	if st == nil || auth == nil || tokens == nil {
		t.Fatal("runner environment did not configure the credential dependencies")
	}
	return &followsSession{env: e, st: st, auth: auth, tokens: tokens, probe: &probe}
}

func testFollowsCredentials(t *testing.T, b backend, mode string) {
	t.Helper()
	session := newFollowsSession(t, b)
	e := session.env
	pool := createTokenPool(t, e, 0)
	r := e.newRunner("builder-1")
	if status, _ := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d", status)
	}
	p := newFollowsPlan(t, e, session.st, pool)
	p.wire(t, e, session.auth, mode)
	if mode != "manual" && mode != "restored" {
		p.checkRefused(t, e, mode)
		return
	}
	id := p.start(t, e, mode)
	if mode == "manual" && p.sourceReads == 0 {
		t.Fatal("start skipped the source check")
	}
	j := p.checkJob(t, e, id, mode)
	l := claimFollows(t, e, pool, r, &j)
	status, body := l.do(l.post(protocol.PathSessionCredentials, protocol.CredentialsRequest{Step: "plan"}))
	result := credentialResult{
		status: status,
		body:   body,
		reads:  session.probe.reads.Load(),
		issues: session.probe.issues.Load(),
	}
	if mode == "manual" {
		result.checkManual(t, session.tokens, &j)
	} else {
		result.checkAutomatic(t)
	}
	checkFollowsAudit(t, session.st, l.id, &j)
}

func (p *followsPlan) checkJob(t *testing.T, e *env, id job.ID, mode string) job.Job {
	t.Helper()
	j, err := e.store.jobs.Get(t.Context(), id)
	if err != nil || j.Trigger == nil || j.Trigger.ID != string(p.row.ID) || j.Trigger.Saver != p.row.LastSaver {
		t.Fatal("missing follows job")
	}
	if mode == "manual" {
		if j.Source != job.SourceAPI || j.StartedByID != p.row.LastSaverID || j.StartedBy != p.row.LastSaver {
			t.Fatal("wrong manual starter")
		}
	} else if j.Source != job.SourceTrigger || j.StartedBy != identity.NamespaceServiceSubject(e.fence.Namespace) || j.StartedByID != "" {
		t.Fatal("wrong automatic starter")
	}
	return j
}

func claimFollows(t *testing.T, e *env, pool string, r *fakeRunner, j *job.Job) *launcher {
	t.Helper()
	work := r.poll(2 * time.Second)
	if work == nil || len(j.Phases) != 1 || work.Operation != j.Phases[0].Operation {
		t.Fatal("runner did not claim the follows plan")
	}
	var s sessionEnv
	s.env, s.pool, s.runner, s.work = e, pool, r, work
	return s.launch()
}

type credentialResult struct {
	status int
	body   []byte
	reads  int32
	issues int32
}

func (res credentialResult) checkManual(t *testing.T, tokens *jobtoken.Service, j *job.Job) {
	t.Helper()
	var creds protocol.CredentialsResponse
	if res.status != http.StatusOK || json.Unmarshal(res.body, &creds) != nil || res.reads != 1 || res.issues != 1 {
		t.Fatalf("manual credentials = %d, starter reads = %d", res.status, res.reads)
	}
	caller, unit, err := tokens.Authenticate(t.Context(), creds.Token)
	if err != nil || caller.Subject != j.StartedBy || caller.JobID != string(j.ID) || unit != j.Spec.Unit ||
		caller.Credential != identity.CredentialJobToken {
		t.Fatal("manual token did not authenticate for the claimed job")
	}
}

func (res credentialResult) checkAutomatic(t *testing.T) {
	t.Helper()
	want, err := json.Marshal(
		protocol.Error{Code: protocol.ErrorNotFound, Message: runner.ErrNotFound.Error(), Supported: ""},
	)
	if err != nil || res.status != http.StatusNotFound || string(res.body) != string(want)+"\n" {
		t.Fatalf("automatic credentials = %d, want the generic 404", res.status)
	}
	if res.issues != 0 {
		t.Fatal("the automatic job reached the token store")
	}
	if res.reads != 0 {
		t.Fatal("the handler looked up a starter without an ID")
	}
}

func checkFollowsAudit(t *testing.T, st followsStore, session string, j *job.Job) {
	t.Helper()
	listing, err := st.List(t.Context(), j.Spec.Unit.Namespace(), tokenAuditPage())
	if err != nil {
		t.Fatal(err)
	}
	var entries []*audit.Entry
	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action == string(runner.AuditRules()[runner.EventCredentialsIssued].Action) {
			entries = append(entries, e)
		}
	}
	if len(entries) != 1 {
		t.Fatalf("credential entries = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.JobID != string(j.ID) || e.Subject != session || e.Namespace != j.Spec.Unit.Namespace() {
		t.Fatal("wrong credential audit scope")
	}
	checkFollowsEvent(t, e, j.Source)
}

func checkFollowsEvent(t *testing.T, e *audit.Entry, source job.SourceKind) {
	t.Helper()
	if source == job.SourceAPI {
		if !holdsChange(*e, "event", "credentials-issued") {
			t.Fatal("missing issue entry")
		}
		return
	}
	if e.Outcome != audit.OutcomeDenied || !holdsChange(*e, "reason", "starter-gone") ||
		!holdsChange(*e, "step", "plan") {
		t.Fatal("wrong denial outcome, reason or step")
	}
	if e.Reason != "starter-gone" || len(e.Changes) != 3 || !holdsChange(*e, "event", "credentials-refused") {
		t.Fatal("unexpected refusal metadata")
	}
}

func (p *followsPlan) checkRefused(t *testing.T, e *env, mode string) {
	t.Helper()
	ns := p.row.Unit.Namespace
	want := p.refusalCase(t, e, mode)
	p.finalReads = 0
	out, err := p.dispatch.Upstream(t.Context(), trigger.Applied{Unit: p.row.Source, Version: "final-1"})
	if err != nil || len(out) != 1 || !errors.Is(out[0].Err, want.cause) || out[0].Job != "" ||
		p.sourceReads != want.sourceReads || p.finalReads != want.finalReads {
		t.Fatalf("want one start refusal, got %d source and %d final reads", p.sourceReads, p.finalReads)
	}
	var filter job.Filter
	filter.Namespace = ns
	page, err := e.store.jobs.List(t.Context(), filter)
	if err != nil || len(page.Jobs) != 0 {
		t.Fatal("want no jobs after start refusal")
	}
	p.checkStartAudit(t, want.subject, want.reason)
}

func (p *followsPlan) checkStartAudit(t *testing.T, subject, reason string) {
	t.Helper()
	listing, err := p.records.List(t.Context(), p.row.Unit.Namespace, tokenAuditPage())
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Action != string(trigger.StartAction) {
			continue
		}
		count++
		checkActorMetadata(t, e, reason)
		if e.Subject != subject || e.Namespace != p.row.Unit.Namespace || e.Outcome != audit.OutcomeDenied ||
			e.ObjectID != p.row.Unit.ID ||
			e.JobID != "" ||
			e.Reason != reason ||
			!holdsChange(*e, "trigger", string(p.row.ID)) {
			t.Fatal("wrong start refusal")
		}
	}
	if count != 1 {
		t.Fatalf("start entries = %d, want 1", count)
	}
}

// followsDenial is a refused start. The reads of the source and of the final
// version show which check refused it: only a start that passes every grant
// check reads the final version again.
type followsDenial struct {
	sourceReads, finalReads int

	subject string
	reason  string
	cause   error
}

func (p *followsPlan) refusalCase(t *testing.T, e *env, mode string) followsDenial {
	t.Helper()
	ns := p.row.Unit.Namespace
	want := trigger.ErrRunAs
	subject := principal.NamespaceSubjectPrefix + "prn-ci"
	reason := "trigger.run-as-denied"
	sources, finals := 0, 1
	switch mode {
	case "disabled", "missing", "unwired":
		subject = "system"
		if mode == "disabled" {
			p.disableActor(t)
		}
	case "bound":
		// The service holds both grants, so only the closed start refuses.
		p.grantService(t)
		sources, finals = 1, 2
	case "revoked":
		// The saver keeps its grants: they never start an automatic plan.
		p.grantService(t)
		f, entry := storetest.GrantWrite(t, p.records, identity.NamespaceObject(ns), followsNow(), "grant:test")
		if err := p.records.RevokeGrant(t.Context(), serviceGrant, f, entry, nil); err != nil {
			t.Fatal(err)
		}
	default:
		// Another person saved the trigger after the event listed it.
		subject = "system"
		p.grantService(t)
		p.row.LastSaverID = newStarter(t, e.store, "other").ID
	}
	return followsDenial{
		sourceReads: sources, finalReads: finals, subject: subject, reason: reason, cause: want,
	}
}

const serviceGrant = "grt-service"

// grantService gives the run-as principal the actions of an automatic start.
func (p *followsPlan) grantService(t *testing.T) {
	t.Helper()
	obj := identity.NamespaceObject(p.row.Unit.Namespace)
	f, entry := storetest.GrantWrite(t, p.records, obj, followsNow(), "grant:test")
	grant := access.Grant{
		ID:      serviceGrant,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: p.row.RunAsID},
		Role:    access.RolePlanner, Object: obj, CreatedBy: "admin", CreatedAt: followsNow(),
		ExpiresAt: nil, Condition: nil,
	}
	if err := p.records.CreateGrant(t.Context(), grant, f, entry, nil); err != nil {
		t.Fatal(err)
	}
}

func checkActorMetadata(t *testing.T, e *audit.Entry, reason string) {
	t.Helper()
	if reason != "trigger.run-as-denied" {
		return
	}
	kind := ""
	if e.Subject == principal.NamespaceSubjectPrefix+"prn-ci" {
		kind = string(identity.KindService)
	}
	if len(e.Changes) != 1 || e.PrincipalKind != kind || e.TokenID != "" ||
		e.IDPSubject != "" ||
		e.Version != "final-1" {
		t.Fatal("unexpected refusal metadata")
	}
}
