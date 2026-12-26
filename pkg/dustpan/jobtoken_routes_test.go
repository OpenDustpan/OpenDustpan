package dustpan_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
)

// jobTokenWriteRoutes returns each route that is not a read and whose actions a
// job token can hold on the unit of its job. The value names what stops a phase
// that did not pass the apply decision, or why the route changes no unit.
//
// A new route with one of these actions fails the test below. Before you add it
// here, give it a guard for such a phase, and a test of the guard.
func jobTokenWriteRoutes() map[string]string {
	const (
		stack  = "/api/stacks/{namespace}/{project}/{stack}"
		update = stack + "/update/{update}"
		guard  = "the state.write guard and the service refuse the job"
		own    = "the handler and the service refuse a job that did not create the update, and the guard refuses the phase"
		never  = "the handler and the service refuse each job"
		lease  = "the start of each update that writes state is guarded, and a preview stores no checkpoint"
		list   = "the action is not on the list of a plan"
		none   = "it changes no unit"
	)

	return map[string]string{
		"PATCH " + stack + "/tags":                                              never,
		"POST " + stack + "/update":                                             guard,
		"POST " + stack + "/refresh":                                            guard,
		"POST " + stack + "/destroy":                                            guard,
		"POST " + stack + "/import":                                             guard,
		"POST " + stack + "/restore/{version}":                                  never,
		"POST " + update:                                                        own,
		"POST " + update + "/cancel":                                            own,
		"POST " + stack + "/preview":                                            none,
		"PATCH " + update + "/checkpoint":                                       lease,
		"PATCH " + update + "/checkpointdelta":                                  lease,
		"PATCH " + update + "/checkpointverbatim":                               lease,
		"PATCH " + update + "/journalentries":                                   lease,
		"POST " + update + "/complete":                                          lease,
		"POST " + update + "/events/batch":                                      lease,
		"POST " + update + "/renew_lease":                                       lease,
		"POST " + stack + "/encrypt":                                            list,
		"POST " + stack + "/batch-encrypt":                                      list,
		"POST " + stack + "/decrypt":                                            none,
		"POST " + stack + "/batch-decrypt":                                      none,
		"POST " + stack + "/decrypt/log-decryption":                             none,
		"POST " + stack + "/decrypt/log-batch-decryption":                       none,
		"POST " + stack + "/state/{version}/reveal":                             none,
		"POST /runner/v1/workspaces/{id}/claims":                                "a claim changes no state: the token reaches only its own job and unit, the body has limits and a job token cannot renew",
		"POST /runner/v1/workspaces/{id}/claims/{claimID}/renew":                "a claim changes no state: the token reaches only its own job and unit, the body has limits and a job token cannot renew",
		"POST /api/v2/workspaces/{id}/state-versions":                           guard,
		"POST /api/v2/state-versions/{state_version_id}/actions/restore":        never,
		"PUT /api/v2/state-uploads/{id}/{token}":                                "only a declared version has an upload URL, and the declare is guarded",
		"PUT /api/v2/json-state-uploads/{id}/{token}":                           "only a declared version has an upload URL, and the declare is guarded",
		"POST /api/v2/state-versions/{state_version_id}/actions/reveal":         none,
		"POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/plan/reveal": none,
		"POST /api/v2/workspaces/{id}/actions/lock":                             "a plan takes the lock of its own run",
		"POST /api/v2/workspaces/{id}/actions/unlock":                           "a job releases only its own lock",
		"LOCK /tofu/state/{namespace}/{workspace}":                              "a plan takes the lock of its own run",
		"UNLOCK /tofu/state/{namespace}/{workspace}":                            "a job releases only its own lock",
		"POST /tofu/state/{namespace}/{workspace}":                              guard,
	}
}

// TestEachWriteRouteOfAJobTokenIsKnown reads the route tables of a server with
// every module. It fails when a route that is not a read gets only actions that a
// job token can hold, and the list above does not name it.
func TestEachWriteRouteOfAJobTokenIsKnown(t *testing.T) {
	t.Parallel()

	known := jobTokenWriteRoutes()
	found := map[string]bool{}

	for _, d := range factsOf(t, newEveryModuleServer(t)).declarations {
		if strings.HasPrefix(d.Pattern, "GET ") || d.Scope == dustpan.RouteScopePublic || len(d.Actions) == 0 {
			continue
		}

		if slices.ContainsFunc(d.Actions, func(a identity.Action) bool {
			return !slices.Contains(identity.JobTokenApplyActions(), a)
		}) {
			continue
		}

		found[d.Pattern] = true

		if known[d.Pattern] == "" {
			t.Errorf("%s of %s: a job token can use it, and no entry names what stops a plan", d.Pattern, d.Adapter)
		}
	}

	for _, pattern := range slices.Sorted(maps.Keys(known)) {
		if !found[pattern] {
			t.Errorf("%s: the server has no such route for a job token, so remove the entry", pattern)
		}
	}
}

// TestJobTokenChangesNoControlOfItsUnit sends the requests that put a manual lock
// on the unit of the job, remove it, give a role on the unit and change its
// override switches. The starter of the job is an administrator of the namespace and may
// do each one, and every route is open. So only the rule for the actions of a job token
// refuses: 403 in each phase, and each refusal writes a denied entry.
func TestJobTokenChangesNoControlOfItsUnit(t *testing.T) {
	t.Parallel()

	const unit = "?unit=opentofu:acme/web"

	for _, tc := range []struct {
		name, method, path, body string
		action                   identity.Action
		want                     int
	}{
		{
			"manual lock", http.MethodPut, "/api/inventory/unit-lock" + unit, `{"reason":"x"}`,
			identity.ActionUnitLock, http.StatusOK,
		},
		{
			"grant", http.MethodPost, "/api/server/namespaces/acme/unit-grants?tool=opentofu&unit=web",
			`{"subject":"principal:prn-alice","role":"admin"}`,
			identity.ActionUnitManageAccess, http.StatusCreated,
		},
		{
			"list of the grants", http.MethodGet, "/api/server/namespaces/acme/unit-grants?tool=opentofu&unit=web", "",
			identity.ActionUnitManageAccess, http.StatusOK,
		},
		{
			"override switches", http.MethodPut, "/api/v2/workspaces/{ws}/override-switches",
			`{"allow-forced-writes":true,"allow-unlocked-writes":true}`,
			identity.ActionUnitSetOverrides, http.StatusOK,
		},
	} {
		for phase, phaseName := range []string{"plan", "apply"} {
			t.Run(tc.name+"/"+phaseName, func(t *testing.T) {
				t.Parallel()

				e := setupJobTokenGuards(t)
				e.setPhase(t, "job-1", phase)
				e.makeStarterAdmin(t)

				req := gateReq{
					method: tc.method, path: strings.ReplaceAll(tc.path, "{ws}", e.wsID), body: tc.body,
					scheme: schemeBearer, user: "",
				}

				e.wantRefusedByTheRule(t, req, tc.action, tc.want)
			})
		}
	}
}

// wantRefusedByTheRule sends req with the job token, and wants the 403 of the rule for the
// actions of a job token and one denied entry for action. An administrator gets want.
func (e gateEnv) wantRefusedByTheRule(t *testing.T, req gateReq, action identity.Action, want int) {
	t.Helper()

	status, body := e.send(t, e.token, req)
	if status != http.StatusForbidden || !strings.Contains(body, identity.JobTokenPhaseText) {
		t.Errorf("answer to the job token = %d %s, want 403 of the rule", status, body)
	}

	if got := e.deniedEntries(t, action); got != 1 {
		t.Errorf("denied %s entries = %d, want 1", action, got)
	}

	// The control: the request is valid, so the refusal is the rule.
	if status, body := e.send(t, adminToken, req); status != want {
		t.Errorf("answer to the person = %d %s, want %d", status, body, want)
	}
}

// makeStarterAdmin gives the starter of job-1 the role admin on the namespace.
func (e gateEnv) makeStarterAdmin(t *testing.T) {
	t.Helper()

	req := gateReq{
		method: http.MethodPost, path: "/api/server/namespaces/acme/grants",
		body: `{"subject":"principal:prn-alice","role":"admin"}`, scheme: schemeBearer, user: "",
	}
	if status, body := e.send(t, adminToken, req); status != http.StatusCreated {
		t.Fatalf("grant for the starter = %d %s, want 201", status, body)
	}
}

// lockPath is the route of the manual lock of a unit.
const lockPath = "/api/inventory/unit-lock"

// TestJobTokenRemovesNoManualLock puts a manual lock of an administrator on the
// unit of the job. The job token of a person who may remove it gets 403 for the
// removal and for the force-unlock, for each tool and in each phase, and the lock
// stays.
func TestJobTokenRemovesNoManualLock(t *testing.T) {
	t.Parallel()

	for _, call := range []struct {
		name, method, path string
		action             identity.Action
	}{
		{"remove", http.MethodDelete, lockPath, identity.ActionUnitLock},
		{"force-unlock", http.MethodPost, lockPath + "/force-unlock", identity.ActionUnitManage},
	} {
		for phase, phaseName := range []string{"plan", "apply"} {
			t.Run("opentofu/"+call.name+"/"+phaseName, func(t *testing.T) {
				t.Parallel()

				e := setupJobTokenGuards(t)
				e.setPhase(t, "job-1", phase)
				e.wantLockStays(t, "?unit=opentofu:acme/web", call.method, call.path, call.action)
			})

			t.Run("pulumi/"+call.name+"/"+phaseName, func(t *testing.T) {
				t.Parallel()

				e := setupJobTokenGuards(t)
				e.bindJobToStack(t)
				e.setPhase(t, "job-1", phase)
				e.wantLockStays(t, "?unit=pulumi:acme/web/prod", call.method, call.path, call.action)
			})
		}
	}
}

// wantLockStays locks the unit of query as the administrator, and wants 403 and
// one denied entry when the job token sends the removal of the lock.
func (e gateEnv) wantLockStays(t *testing.T, query, method, path string, action identity.Action) {
	t.Helper()

	lock := gateReq{
		method: http.MethodPut, path: lockPath + query, body: `{"reason":"x"}`, scheme: schemeBearer, user: "",
	}
	if status, body := e.send(t, adminToken, lock); status != http.StatusOK {
		t.Fatalf("lock of the administrator = %d %s, want 200", status, body)
	}

	req := gateReq{method: method, path: path + query, body: "", scheme: schemeBearer, user: ""}

	if status, body := e.send(t, e.token, req); status != http.StatusForbidden {
		t.Errorf("answer to the job token = %d %s, want 403", status, body)
	}

	if got := e.deniedEntries(t, action); got != 1 {
		t.Errorf("denied %s entries = %d, want 1", action, got)
	}

	// The control: the lock is still there, so the administrator removes it.
	if status, body := e.send(t, adminToken, req); status != http.StatusNoContent {
		t.Errorf("answer to the administrator = %d %s, want 204", status, body)
	}
}

// TestJobTokenChangesNoTagsOfItsStack sends a change of the tags with the job
// token of the stack, in each phase. The starter of the job may make the change.
func TestJobTokenChangesNoTagsOfItsStack(t *testing.T) {
	t.Parallel()

	for phase, phaseName := range []string{"plan", "apply"} {
		t.Run(phaseName, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenGuards(t)
			e.bindJobToStack(t)
			e.setPhase(t, "job-1", phase)

			req := stackReq(http.MethodPatch, "/tags", `{"owner":"mallory"}`)

			if status, body := e.send(t, e.token, req); status != http.StatusForbidden {
				t.Errorf("answer to the job token = %d %s, want 403", status, body)
			}

			if got := e.deniedEntries(t, identity.ActionUnitWrite); got != 1 {
				t.Errorf("denied entries = %d, want 1", got)
			}

			// The control: the request is valid, so the refusal is the rule.
			if status, body := e.send(t, adminToken, req); status != http.StatusOK {
				t.Errorf("answer to the administrator = %d %s, want 200", status, body)
			}
		})
	}
}
