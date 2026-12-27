package dustpan_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/trigger"
)

const (
	followsService   = "svc-plan"
	followsServiceID = "prn-svc-plan"
	sharedValue      = "shared-output-value"
)

// boundTriggers answers with one follows trigger that matches the job. No
// start path makes such a row and job yet, as a restored backup could.
type boundTriggers struct {
	trigger.Store

	row trigger.Trigger
}

func (s *boundTriggers) Get(_ context.Context, _ namespace.Name, id trigger.ID) (trigger.Trigger, error) {
	if id != s.row.ID {
		return trigger.Trigger{}, trigger.ErrNotFound
	}

	return s.row, nil
}

// TestAutomaticJobReadsNoSharedOutput sends the job token of an automatic job
// to the routes of a complete server. The sharing rule, the trigger, the
// service principal and its grants all match, so only the refusals of
// automatic reads stop the read. The control case has the same token and rule,
// but no trigger, and reads the value.
func TestAutomaticJobReadsNoSharedOutput(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		source job.SourceKind
		ref    *job.TriggerRef
		want   int
	}{
		{"job with no trigger", job.SourceAPI, nil, http.StatusOK},
		{"automatic job", job.SourceTrigger, &job.TriggerRef{ID: "trg-1", Saver: "alice"}, http.StatusNotFound},
		{"automatic job with no reference", job.SourceTrigger, nil, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, route := range []string{"inventory", "tfe"} {
				e, sourceID := setupAutomaticRead(t, tc.source, tc.ref)
				e.checkSharedRead(t, route, sourceID, tc.want)
			}
		})
	}
}

// TestDisabledStarterReadsNoSharedOutput disables the starter of a job after
// the authentication of its token: the token port of the fixture still answers
// an enabled starter. The routes of a complete server must refuse the read.
func TestDisabledStarterReadsNoSharedOutput(t *testing.T) {
	t.Parallel()

	for _, route := range []string{"inventory", "tfe"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()

			e, sourceID := setupAutomaticReadWith(t, job.SourceAPI, nil, storedGrants(t))
			e.grantPlanner(t)
			e.readShared(t, route, sourceID, http.StatusOK)

			entry := storetest.ServerChange(e.now, principal.Ref(followsServiceID))
			if err := e.f.store.DisablePrincipal(t.Context(), followsServiceID, entry); err != nil {
				t.Fatalf("disable the starter: %v", err)
			}

			e.readShared(t, route, sourceID, http.StatusForbidden)
		})
	}
}

// storedGrants returns the option that decides with the stored grants of st. The
// fixture allows every action without it.
func storedGrants(t *testing.T) func(st *sqlite.Store) []dustpan.Option {
	t.Helper()

	return func(st *sqlite.Store) []dustpan.Option {
		authz, err := access.NewAuthorizer(access.AuthorizerConfig{
			Store: st, Callers: st, Principals: st, Collections: nil, Units: st, Now: nil,
		})
		if err != nil {
			t.Fatalf("authorizer: %v", err)
		}

		return []dustpan.Option{dustpan.WithAuthorizer(authz)}
	}
}

// grantPlanner lets the starter of the job read outputs in the namespace.
func (e gateEnv) grantPlanner(t *testing.T) {
	t.Helper()

	fence := e.fence(t)
	entry := storetest.ServerChange(e.now, principal.Ref(followsServiceID))
	entry.Namespace, entry.FenceVersion = "acme", fence.FailoverVersion
	grant := access.Grant{
		CreatedAt: e.now, Condition: nil, ExpiresAt: nil, Object: identity.NamespaceObject("acme"),
		ID: "grt-plan", Role: access.RolePlanner, CreatedBy: "prn-alice",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: followsServiceID},
	}
	if err := e.f.store.CreateGrant(t.Context(), grant, fence, entry, nil); err != nil {
		t.Fatalf("grant the planner role: %v", err)
	}
}

// checkSharedRead reads the shared outputs through one route with the job
// token. A refusal must show no value and write one denied entry.
func (e gateEnv) checkSharedRead(t *testing.T, route, sourceID string, want int) {
	t.Helper()

	e.readShared(t, route, sourceID, want)

	if want != http.StatusOK {
		e.wantAutomaticDenial(t, route)
	}
}

// readShared reads the shared outputs through one route. Only an allowed read
// shows the value.
func (e gateEnv) readShared(t *testing.T, route, sourceID string, want int) {
	t.Helper()

	req := authRequest{
		method: http.MethodGet, path: "/api/dustpan/v1/namespaces/acme/units/" + sourceID + "/outputs",
		auth: "token " + e.token, body: "",
	}
	if route == "tfe" {
		req.path = "/api/v2/workspaces/" + sourceID + "/current-state-version-outputs"
		req.auth = "Bearer " + e.token
	}

	status, body := doWithAuth(t, e.f, req)
	if status != want || strings.Contains(body, sharedValue) != (want == http.StatusOK) {
		t.Errorf("%s: GET %s = %d %s, want %d", route, req.path, status, body, want)
	}
}

// wantAutomaticDenial requires one denied entry that names the cause. With
// matching rows the cause is the missing proof of the start, so another cause
// shows a check that the server does not wire.
func (e gateEnv) wantAutomaticDenial(t *testing.T, route string) {
	t.Helper()

	status, body := doWithAuth(t, e.f, authRequest{
		method: http.MethodGet, path: "/api/audit/entries?organization=acme&pageSize=100",
		auth: "Bearer " + adminToken, body: "",
	})
	if status != http.StatusOK {
		t.Fatalf("%s: read the audit entries = %d %s", route, status, body)
	}

	if n := strings.Count(body, "the job has no valid trigger start"); n != 1 {
		t.Errorf("%s: %d denied entries name the missing trigger start, want 1: %s", route, n, body)
	}
}

// setupAutomaticRead shares the outputs of acme/src with the unit of job-1 and
// gives job-1 the service principal as its starter.
func setupAutomaticRead(t *testing.T, source job.SourceKind, ref *job.TriggerRef) (gateEnv, string) {
	t.Helper()

	return setupAutomaticReadWith(t, source, ref, func(*sqlite.Store) []dustpan.Option { return nil })
}

// setupAutomaticReadWith is setupAutomaticRead with more options of the server.
func setupAutomaticReadWith(
	t *testing.T, source job.SourceKind, ref *job.TriggerRef, more func(*sqlite.Store) []dustpan.Option,
) (gateEnv, string) {
	t.Helper()

	triggers := new(boundTriggers)
	e := setupJobGate(t, func(st *sqlite.Store) (time.Time, []dustpan.Option) {
		now, err := st.DatabaseNow(t.Context())
		if err != nil {
			t.Fatalf("database now: %v", err)
		}
		triggers.Store = st.Triggers()

		return now.UTC().Truncate(time.Second), append(
			more(st), dustpan.WithTriggerStore(triggers, st.TriggerLimits()),
		)
	})

	sourceID := e.shareSource(t)
	unit := e.jobMatch(t).Token.Unit

	triggers.row = trigger.Trigger{
		ID: "trg-1", Kind: trigger.KindFollows, Frequency: trigger.Frequency{Preset: "", Cron: ""}, Enabled: true,
		Unit:      graph.Unit{Namespace: "acme", Tool: unit.Tool(), ID: unit.UnitID()},
		Source:    graph.Unit{Namespace: "acme", Tool: "opentofu", ID: sourceID},
		LastSaver: "alice", LastSaverID: "prn-alice", RunAsID: followsServiceID, Paths: trigger.StoredPaths(""),
	}

	p := principal.Principal{
		CreatedAt: e.now, UpdatedAt: e.now, DisabledAt: time.Time{}, ID: followsServiceID, Subject: followsService,
		DisplayName: "Plan service", Kind: principal.KindService, Source: principal.SourceLocal, Namespace: "acme",
		GroupCount: 0, BreakGlass: false,
	}
	fence := e.fence(t)
	entry := storetest.ServerChange(e.now, principal.Ref(p.ID))
	entry.Namespace, entry.FenceVersion = "acme", fence.FailoverVersion
	if err := e.f.store.CreateNamespacePrincipal(t.Context(), p, fence, entry); err != nil {
		t.Fatalf("create the service principal: %v", err)
	}

	e.jobs.update(t, "job-1", func(j *job.Job) {
		j.StartedBy, j.StartedByID = followsService, followsServiceID
		j.Source, j.Trigger = source, ref
		j.Spec.Operation = job.OperationPlan
		j.Phases[0].Operation = "op-1"
	})

	for d := range e.tokens.matches {
		m := e.tokens.matches[d]
		m.Token.StarterID, m.Claim.JobStarterID, m.Claim.StarterRecordID = followsServiceID, followsServiceID, followsServiceID
		m.Claim.Starter.Subject, m.Claim.Starter.Kind = followsService, identity.KindService
		e.tokens.matches[d] = m
	}

	return e, sourceID
}

// shareSource makes the workspace acme/src with one output, and a sharing rule
// from it to the unit of job-1. It returns the ID of the workspace.
func (e gateEnv) shareSource(t *testing.T) string {
	t.Helper()

	state, err := json.Marshal(map[string]any{
		"version": 4, "serial": 1, "lineage": "l1", "resources": []any{},
		"outputs": map[string]any{"greeting": map[string]any{"value": sharedValue, "type": "string"}},
	})
	if err != nil {
		t.Fatalf("encode the state: %v", err)
	}

	for _, c := range []call{
		{method: "LOCK", path: "/tofu/state/acme/src", body: `{"ID":"src"}`},
		{method: http.MethodPost, path: "/tofu/state/acme/src?ID=src", body: string(state)},
		{method: "UNLOCK", path: "/tofu/state/acme/src", body: `{"ID":"src"}`},
	} {
		if status, body := tofuDoPath(t, e.f, c.method, c.path, c.body); status != http.StatusOK {
			t.Fatalf("%s %s = %d %s", c.method, c.path, status, body)
		}
	}

	id := e.workspaceID(t, "src")
	producer, err := identity.UnitObject("opentofu", "acme", "src")
	if err != nil {
		t.Fatalf("producer: %v", err)
	}

	fence := e.fence(t)
	rule := outputshare.Rule{
		CreatedAt: e.now, ID: "osr-aaaaaaaaaaaaaaaaaaaa", CreatedBy: "prn-alice", Producer: producer.WithUnitID(id),
		Consumer: outputshare.Consumer{
			Kind: outputshare.ConsumerUnit, Namespace: "acme", ID: e.jobMatch(t).Token.Unit.UnitID(),
		},
		Shares: outputshare.AllPlain(), Version: 1,
	}
	entry := storetest.ServerChange(e.now, "unit:acme/"+id)
	entry.Namespace, entry.Action = "acme", string(identity.ActionUnitManage)
	entry.FenceVersion = fence.FailoverVersion
	if err := e.f.store.OutputSharing().Put(t.Context(), rule, fence, entry); err != nil {
		t.Fatalf("save the sharing rule: %v", err)
	}

	return id
}

func (e gateEnv) fence(t *testing.T) namespace.Fence {
	t.Helper()

	ns, err := e.f.store.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("namespace: %v", err)
	}

	return ns.Fence()
}
