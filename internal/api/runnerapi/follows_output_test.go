package runnerapi_test

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/triggersvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/trigger"
)

type outputStore interface {
	dustpan.StorePorts
	inventory.Reader
	dustpan.OutputSharingStore
}

func (s *followsSession) outputServer(t *testing.T, st outputStore) http.Handler {
	t.Helper()
	var settings, triggers dustpan.Option
	switch db := s.st.(type) {
	case *sqlite.Store:
		settings = dustpan.WithSettings(db.SettingStore(), access.SettingDeclarations(), nil)
		triggers = dustpan.WithTriggerStore(db.Triggers(), db.TriggerLimits())
	case *postgres.Store:
		settings = dustpan.WithSettings(db.SettingStore(), access.SettingDeclarations(), nil)
		triggers = dustpan.WithTriggerStore(db.Triggers(), db.TriggerLimits())
	default:
		t.Fatal("missing server stores")
	}
	blobs, err := fs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := secret.NewBuiltinWrapper(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	key := rand.Text() + rand.Text()
	auth, err := identity.NewStaticToken("ada", key)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := dustpan.NewServer(
		dustpan.WithInstallation(installationName),
		dustpan.WithNamespaceStore(st),
		dustpan.WithStackStore(st),
		dustpan.WithUpdateStore(st),
		dustpan.WithCheckpointStore(st),
		dustpan.WithEventStore(st),
		dustpan.WithSecretKeyStore(st),
		dustpan.WithAuthenticator(auth),
		dustpan.WithWorkspaceStore(st),
		dustpan.WithStateStore(st),
		dustpan.WithBlobStore(blobs),
		dustpan.WithInventoryReader(st),
		dustpan.WithSecretWrapper(wrapper),
		settings,
		triggers,
		dustpan.WithAuthorizer(s.auth),
		dustpan.WithJobStore(s.store.jobs),
		dustpan.WithJobTokenStore(s.store.jobtokens),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err = srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	s.seedOutputs(t, st, h, key)
	return h
}

func (s *followsSession) seedOutputs(t *testing.T, st outputStore, h http.Handler, key string) {
	t.Helper()
	svc, err := collection.NewService(collection.Config{Store: st, Namespaces: st, Now: followsNow})
	if err != nil {
		t.Fatal(err)
	}
	_, e := storetest.GrantWrite(t, st, identity.NamespaceObject("acme"), followsNow(), "collection:infra")
	col, err := svc.Create(t.Context(), collection.Ref{Namespace: "acme", Name: "infra"}, e)
	if err != nil {
		t.Fatal(err)
	}
	move := collection.Move{
		Unit:     collection.UnitRef{Namespace: "acme", Tool: "opentofu", Name: "base"},
		From:     "",
		To:       col.Ref,
		ToID:     col.ID,
		EndsLock: false,
	}
	if err = svc.SetUnit(t.Context(), move, e); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, path, body string }{
		{"LOCK", "", `{"ID":"base"}`},
		{http.MethodPost, "?ID=base", `{"version":4,"serial":1,"lineage":"l1","resources":[],"outputs":{"greeting":{"value":"canary-output","type":"string"}}}`},
		{"UNLOCK", "", `{"ID":"base"}`},
	} {
		req := httptest.NewRequestWithContext(
			t.Context(),
			c.method,
			"/tofu/state/acme/base"+c.path,
			strings.NewReader(c.body),
		)
		req.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("seed %s: %d", c.method, w.Code)
		}
	}
}

func (s *followsSession) shareOutputs(t *testing.T, p *followsPlan, rules outputshare.Store) {
	t.Helper()
	obj := identity.NamespaceObject("acme")
	f, entry := storetest.GrantWrite(t, s.st, obj, followsNow(), "grant:test")
	var g access.Grant
	g.ID, g.Object, g.Role = "grt-outputs", obj, access.RoleMaintainer
	g.Subject = access.Subject{Kind: access.SubjectPrincipal, ID: p.row.RunAsID}
	g.CreatedBy, g.CreatedAt = "admin", followsNow()
	if err := s.st.CreateGrant(t.Context(), g, f, entry, nil); err != nil {
		t.Fatal(err)
	}
	source := p.units[p.row.Source]
	rule := outputshare.Rule{
		CreatedAt: followsNow(), ID: "osr-aaaaaaaaaaaaaaaaaaaa", CreatedBy: p.row.LastSaverID, Producer: source,
		Consumer: outputshare.Consumer{Kind: outputshare.ConsumerUnit, Namespace: "acme", ID: p.row.Unit.ID},
		Shares:   outputshare.AllPlain(), Version: 1,
	}
	entry = storetest.ServerChange(followsNow(), "unit:acme/"+source.UnitID())
	entry.Namespace, entry.Action, entry.FenceVersion = "acme", string(
		identity.ActionUnitManage,
	), s.fence.FailoverVersion
	if err := rules.Put(t.Context(), rule, s.fence, entry); err != nil {
		t.Fatal(err)
	}
}

// Restore the job and a live token directly, bypassing runner credential issuance.
func (s *followsSession) restoreOutputJob(t *testing.T, j *job.Job) string {
	t.Helper()
	ctx := t.Context()
	kind := job.RunnerKind(j.Spec.Pool)
	start := &durable.StartRequest{Key: job.PhaseKey(j.ID, 0), Kind: kind, Version: 1, Input: nil}
	stored, created, err := s.store.jobs.Create(ctx, *j, start, s.fence, nil)
	if err != nil || !created {
		t.Fatalf("create job: %v, %v", created, err)
	}
	*j = stored
	var claim durable.ClaimRequest
	claim.Owner, claim.Kinds, claim.Lease = "builder", []durable.Kind{kind}, time.Minute
	op, err := s.store.operations.Claim(ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	entry := storetest.ServerChange(followsNow(), "job:"+string(j.ID))
	entry.Namespace, entry.FenceVersion = "acme", s.fence.FailoverVersion
	tok, err := s.tokens.Issue(ctx, &jobtoken.IssueRequest{
		StarterID: j.StartedByID, StarterSubject: j.StartedBy, Job: stored,
		Claim: op.Claim, ExpiresAt: op.UpdatedAt.Add(time.Minute), Fence: s.fence, Entry: entry,
	})
	if err != nil {
		t.Fatal(err)
	}
	return tok.Reveal()
}

type outputFixture struct {
	*followsSession

	st      outputStore
	rules   outputshare.Store
	source  identity.Object
	handler http.Handler
}

func (s *outputFixture) checkOutputAuthority(t *testing.T, j *job.Job, raw string) {
	t.Helper()
	st, rules, source := s.st, s.rules, s.source
	collections, err := collection.NewService(collection.Config{Store: st, Namespaces: st, Now: followsNow})
	if err != nil {
		t.Fatal(err)
	}
	reads, err := outputsharesvc.NewJobReads(s.store.jobs, st, collections, rules, followsNow)
	if err != nil {
		t.Fatal(err)
	}
	check, err := trigger.NewOutputReadCheck(
		s.followsSession.st.Triggers(),
		triggersvc.SaverRecords{Records: s.followsSession.st},
		s.auth,
	)
	if err != nil {
		t.Fatal(err)
	}
	var req outputshare.ReadRequest
	req.Caller, _, err = s.tokens.Authenticate(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	req.Producer.Unit = source
	if err = reads.WithTriggers(check, s.followsSession.st).CheckFollowsAuthority(t.Context(), j, &req); err != nil {
		t.Fatalf("authority before start proof: %v", err)
	}
}

func TestFollowsOutputProof(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			s := newFollowsSession(t, b)
			pool := createTokenPool(t, s.env, 0)
			p := newFollowsPlan(t, s.env, s.st, pool)
			p.wire(t, s.env, s.auth, "bound")
			st, ok := s.st.(outputStore)
			if !ok {
				t.Fatal("missing output stores")
			}
			rules := st.OutputSharing()
			s.shareOutputs(t, p, rules)
			fixture := outputFixture{
				followsSession: s,
				st:             st,
				rules:          rules,
				source:         p.units[p.row.Source],
				handler:        s.outputServer(t, st),
			}
			fixture.exerciseOutputs(t, p)
		})
	}
}

func (s *outputFixture) exerciseOutputs(t *testing.T, p *followsPlan) {
	t.Helper()
	source := s.source
	// A second refusal on the same token would exercise the rate limiter.
	for _, route := range []outputRoute{
		{"/api/dustpan/v1/namespaces/acme/units/" + source.UnitID() + "/outputs", "token "},
		{"/api/v2/workspaces/" + source.UnitID() + "/current-state-version-outputs", "Bearer "},
	} {
		for _, kind := range []job.SourceKind{job.SourceAPI, job.SourceTrigger} {
			j := planFixture(
				credentialsJob{pool: p.pool, unit: p.units[p.row.Unit], starterID: p.row.RunAsID, timeout: 0},
			)
			j.StartedBy, j.Source = principal.NamespaceSubjectPrefix+"prn-ci", kind
			if kind == job.SourceTrigger {
				j.Trigger = &job.TriggerRef{ID: string(p.row.ID), Saver: p.row.LastSaver}
			}
			raw := s.restoreOutputJob(t, &j)
			if kind == job.SourceTrigger {
				s.checkOutputAuthority(t, &j, raw)
			}
			s.checkOutputRoute(t, &j, raw, route)
		}
	}
}

type outputRoute struct{ path, scheme string }

func (s *followsSession) outputAudit(t *testing.T) []audit.Entry {
	t.Helper()
	listing, err := s.st.List(t.Context(), "acme", tokenAuditPage())
	if err != nil {
		t.Fatal(err)
	}
	return listing.Entries
}

func (s *outputFixture) checkOutputRoute(t *testing.T, j *job.Job, raw string, route outputRoute) {
	t.Helper()
	h := s.handler
	before := s.outputAudit(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, route.path, nil)
	req.Header.Set("Authorization", route.scheme+raw)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if j.Source == job.SourceAPI {
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "canary-output") {
			t.Fatalf("%s control missing output, status %d", route.path, w.Code)
		}
		return
	}
	after := s.outputAudit(t)
	if len(before) == 0 || len(after) != len(before)+1 || after[0].Sequence <= before[0].Sequence {
		t.Fatalf("%s: expected one new audit entry, got %d -> %d", route.path, len(before), len(after))
	}
	body := `{"message":"unit not found","code":404,"errorCode":"unit.not-found"}`

	if route.scheme == "Bearer " {
		body = `{"errors":[{"status":"404","code":"workspace.not-found","title":"not found","detail":"not found"}]}`
	}
	if w.Code != http.StatusNotFound || w.Body.String() != body+"\n" {
		t.Fatalf("%s: expected concealed 404, got status %d", route.path, w.Code)
	}
	a := &after[0]
	s.checkOutputDenial(t, j, route, a)
	if leakedOutput(a, w.Header()) {
		t.Fatalf("%s: denial leaked output or metadata", route.path)
	}
}

func leakedOutput(a *audit.Entry, headers http.Header) bool {
	return a.Version != "" || a.ValuePath != "" || a.ValueCount != nil || len(a.Changes) != 0 ||
		strings.Contains(fmt.Sprint(headers, a), "canary-output")
}

func (s *outputFixture) checkOutputDenial(t *testing.T, j *job.Job, route outputRoute, a *audit.Entry) {
	t.Helper()
	source := s.source
	object := "unit:acme/" + source.UnitID()
	scope := "job " + string(j.ID) + " on unit " + source.UnitID() + " of namespace acme"
	if route.scheme == "Bearer " {
		object = source.String()
		scope = j.Spec.Unit.UnitID()
	}
	reason := "read of outputs denied by the check grant for " + scope + ": the job has no valid trigger start"
	if a.PrincipalKind != string(identity.KindService) ||
		a.Subject != principal.NamespaceSubjectPrefix+"prn-ci" ||
		a.Namespace != "acme" ||
		a.Action != string(identity.ActionUnitReadOutputs) ||
		a.JobID != string(j.ID) ||
		a.Object != object ||
		a.ObjectID != source.UnitID() ||
		a.Outcome != audit.OutcomeDenied ||
		a.Reason != reason {
		t.Fatalf("%s: wrong denial scope or reason", route.path)
	}
}
