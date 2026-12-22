package dustpan_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// routeListPage is the page that the refusal names.
const routeListPage = "docs/guides/job-token-routes.md"

// refusedJobTokenRoutes gives the reason of each route that is not for a job token
// although each of its actions is on the list of a job token, or although it needs
// no action. A route with another action needs no entry: that action is the
// decision.
func refusedJobTokenRoutes() map[string]string {
	const (
		stack   = "/api/stacks/{namespace}/{project}/{stack}"
		version = "/api/v2/state-versions/{state_version_id}"
		ns      = "/api/dustpan/v1/namespaces/{namespace}"
		unit    = ns + "/units/{unit_id}"
		console = "a view of the console, and no CLI reads it in a run"
		history = "a job never goes back to an older state"
		signIn  = "a sign-in of a person or of another service"
		plan    = "it describes the unit or the namespace, and a run does not need it"
		others  = "it names other jobs or persons"
	)

	return map[string]string{
		"GET " + stack + "/state-at/{at}/resources":                  console,
		"GET " + stack + "/state/diff":                               console,
		"GET " + stack + "/state/{version}/outputs":                  console,
		"GET " + stack + "/state/{version}/resources":                console,
		"GET " + stack + "/state/{version}/resources/{urn}":          console,
		"POST " + stack + "/state/{version}/reveal":                  console,
		"POST " + stack + "/restore/{version}":                       history,
		"PATCH " + stack + "/tags":                                   "a job never changes the tags",
		"GET /api/v2/state-versions":                                 console,
		"GET " + version + "/diff":                                   console,
		"GET " + version + "/resources":                              console,
		"GET " + version + "/resources/{address}":                    console,
		"POST " + version + "/actions/reveal":                        console,
		"POST " + version + "/actions/restore":                       history,
		"GET /api/v2/workspaces/{id}/override-switches":              console,
		"GET /api/v2/workspaces/{workspace_id}/state-at/{at}":        console,
		"GET /api/dustpan/v1/units/{ref}/state":                      console,
		"GET /api/inventory/unit-lock":                               others,
		"GET " + ns + "/freezes":                                     plan,
		"GET " + ns + "/jobs":                                        others,
		"GET " + ns + "/jobs/{job_id}/logs/{phase}":                  others,
		"GET " + ns + "/settings/unit-defaults":                      plan,
		"GET " + unit + "/context":                                   plan,
		"GET " + unit + "/dependents":                                plan,
		"GET " + unit + "/drift":                                     plan,
		"GET " + unit + "/proxy-rules":                               plan,
		"GET " + unit + "/proxy-rules/rendered":                      plan,
		"GET " + unit + "/settings":                                  plan,
		"GET " + unit + "/settings/suggestions":                      plan,
		"GET " + unit + "/triggers":                                  plan,
		"GET " + unit + "/triggers/{trigger_id}":                     plan,
		"POST /runner/v1/workspaces/{id}/claims/{claimID}/renew":     "the launcher renews a claim, and never the job",
		"GET /api/dustpan/v1/plugin-downloads/{token}/{file}":        "the token in the path is the credential",
		"GET /api/server/sign-in/{provider}":                         signIn,
		"GET /api/server/sign-in/{provider}/callback":                signIn,
		"GET /oidc/{nsid}/.well-known/openid-configuration":          "a verifier reads it with no credential",
		"GET /oidc/{nsid}/jwks":                                      "a verifier reads it with no credential",
		"POST /api/dustpan/v1/local-users/redeem":                    signIn,
		"POST " + ns + "/trust-rules/exchange":                       signIn,
		"POST /api/dustpan/v1/sign-in/passkey/begin":                 signIn,
		"POST /api/dustpan/v1/sign-in/passkey/finish":                signIn,
		"POST /api/dustpan/v1/sign-in/password":                      signIn,
		"POST /api/dustpan/v1/sign-in/providers/{provider}/password": signIn,
		"POST /webhooks/{hookID}":                                    "the signature of the Git host is the credential",
	}
}

// wildcard matches a wildcard of a ServeMux pattern.
var wildcard = regexp.MustCompile(`\{[^/]*\}`)

// requestOfPattern returns a request that matches pattern.
func requestOfPattern(t *testing.T, pattern string) *http.Request {
	t.Helper()

	method, path, found := strings.Cut(pattern, " ")
	if !found {
		t.Fatalf("pattern %q has no method", pattern)
	}

	return httptest.NewRequestWithContext(t.Context(), method, wildcard.ReplaceAllString(path, "x"), nil)
}

// TestEachRouteHasAJobTokenDecision reads the route tables of a server with every
// module. It fails for a route that is neither on the list of a job token nor
// refused with a reason, and for a refused route that a pattern of the list
// matches.
func TestEachRouteHasAJobTokenDecision(t *testing.T) {
	t.Parallel()

	allowed, refused := dustpan.ListedJobTokenRoutes(), refusedJobTokenRoutes()
	known := map[string]bool{}

	for _, d := range factsOf(t, newEveryModuleServer(t)).declarations {
		known[d.Pattern] = true

		otherAction := slices.ContainsFunc(d.Actions, func(a identity.Action) bool {
			return !slices.Contains(identity.JobTokenApplyActions(), a)
		})
		onList := slices.Contains(allowed, d.Pattern)

		if onList && refused[d.Pattern] != "" {
			t.Errorf("%s of %s: the route is on the list and refused", d.Pattern, d.Adapter)
		}

		if !onList && refused[d.Pattern] == "" && !otherAction {
			t.Errorf("%s of %s: decide if a job token can call the route", d.Pattern, d.Adapter)
		}

		if got := dustpan.JobTokenRouteListed(requestOfPattern(t, d.Pattern)); got != onList {
			t.Errorf("%s of %s: the list matches = %t, want %t", d.Pattern, d.Adapter, got, onList)
		}
	}

	for _, pattern := range slices.Concat(allowed, slices.Collect(maps.Keys(refused))) {
		if !known[pattern] {
			t.Errorf("%s: the server has no such route, so remove the entry", pattern)
		}
	}
}

// TestJobTokenGuideListsTheRoutes compares the page that the refusal names with the
// list of the server.
func TestJobTokenGuideListsTheRoutes(t *testing.T) {
	t.Parallel()

	page, err := os.ReadFile("../../" + routeListPage)
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	rows := regexp.MustCompile("(?m)^\\| `([A-Z]+ /[^`]*)` \\|").FindAllStringSubmatch(string(page), -1)
	listed := make([]string, 0, len(rows))

	for _, m := range rows {
		listed = append(listed, m[1])
	}

	want := dustpan.ListedJobTokenRoutes()
	slices.Sort(listed)
	slices.Sort(want)

	if !slices.Equal(listed, want) {
		t.Errorf("the guide lists\n%s\nwant\n%s", strings.Join(listed, "\n"), strings.Join(want, "\n"))
	}
}

// TestJobTokenRouteOffTheList sends the job token to routes that a person with the
// same rights can read. Each one answers 403 with the page of the list, and writes
// one denied entry that names the route and not the path.
func TestJobTokenRouteOffTheList(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, scheme, path, route string
	}{
		{
			"lock of a unit", schemeBearer, "/api/inventory/unit-lock?unit=opentofu:acme/web",
			"GET /api/inventory/unit-lock",
		},
		{
			"state versions", schemeBearer, "/api/v2/state-versions",
			"GET /api/v2/state-versions",
		},
		{
			"override switches", schemeToken, "/api/v2/workspaces/{ws}/override-switches",
			"GET /api/v2/workspaces/{id}/override-switches",
		},
		{"path with a secret", schemeBearer, "/api/dustpan/v1/no-such-route/secret-in-path", "an unknown route"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			req := gateReq{
				method: http.MethodGet,
				path:   strings.ReplaceAll(tc.path, "{ws}", e.wsID),
				body:   "",
				scheme: tc.scheme,
				user:   "",
			}

			// The second refusal is in the same window, so it writes no entry.
			e.wantRouteRefused(t, req)
			e.wantRouteRefused(t, req)

			reasons := e.routeRefusals(t)
			if len(reasons) != 1 || !strings.HasSuffix(reasons[0], " on "+tc.route) {
				t.Errorf("denied entries = %q, want one for %s", reasons, tc.route)
			}

			if status, body := e.send(t, adminToken, req); status == http.StatusForbidden {
				t.Errorf("answer to a person = %d %s, want no refusal", status, body)
			}
		})
	}
}

// wantRouteRefused wants 403 with the page of the list for the job token.
func (e gateEnv) wantRouteRefused(t *testing.T, req gateReq) {
	t.Helper()

	status, body := e.send(t, e.token, req)
	if status != http.StatusForbidden || !strings.Contains(body, routeListPage) {
		t.Errorf("answer = %d %s, want 403 with %s", status, body, routeListPage)
	}
}

// routeRefusals returns the reasons of the entries of refused routes in acme.
func (e gateEnv) routeRefusals(t *testing.T) []string {
	t.Helper()

	list, err := e.f.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var reasons []string

	for i := range list.Entries {
		if entry := &list.Entries[i]; entry.Action == "caller:use-route" && entry.Outcome == audit.OutcomeDenied {
			reasons = append(reasons, entry.Reason)
		}
	}

	return reasons
}

// readJob reads the document of the job id with token.
func (e gateEnv) readJob(t *testing.T, token, id string) (int, string) {
	t.Helper()

	return e.send(t, token, gateReq{
		method: http.MethodGet, path: "/api/dustpan/v1/namespaces/acme/jobs/" + id, body: "", scheme: schemeBearer,
		user: "",
	})
}

// TestJobTokenReadsItsOwnJob reads the document of the job with its token, and the
// document of another job of the same unit. Only the first one answers, and it
// holds no name.
func TestJobTokenReadsItsOwnJob(t *testing.T) {
	t.Parallel()

	for name, setup := range map[string]func(*testing.T) gateEnv{
		"with the list": setupJobTokenStateGate, "without the list": setupJobTokenGuards,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkOwnJob(t, setup(t))
		})
	}
}

// checkOwnJob makes the requests of TestJobTokenReadsItsOwnJob.
func checkOwnJob(t *testing.T, e gateEnv) {
	t.Helper()

	e.addJobToken(t, "job-2")

	e.jobs.update(t, "job-1", func(j *job.Job) {
		j.StartedBy, j.Spec.Executor = "alice", job.ExecutorRunner
	})

	status, body := e.readJob(t, e.token, "job-1")
	if status != http.StatusOK || !strings.Contains(body, `"tokenLimit"`) {
		t.Errorf("own job = %d %s, want 200 with the limit", status, body)
	}

	if strings.Contains(body, "alice") {
		t.Errorf("the own job names its starter: %s", body)
	}

	status, body = e.readJob(t, adminToken, "job-1")
	if status != http.StatusOK || !strings.Contains(body, "alice") {
		t.Errorf("answer to a person = %d %s, want the starter", status, body)
	}

	for _, id := range []string{"job-2", "job-999"} {
		if status, body = e.readJob(t, e.token, id); status != http.StatusNotFound {
			t.Errorf("%s = %d %s, want 404", id, status, body)
		}
	}

	if got := e.deniedEntries(t, identity.ActionJobRead); got != 1 {
		t.Errorf("denied entries = %d, want 1 for both requests in one window", got)
	}
}
