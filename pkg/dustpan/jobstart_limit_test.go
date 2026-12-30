package dustpan_test

import (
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
	"opendustpan.org/opendustpan/pkg/trigger"
)

// limitCallers are the administrators of a limitWorld. Each has its own count. The
// token of each one is its name with limitTokenEnd.
const (
	limitCallers  = "ada bob eve joe"
	limitTokenEnd = "-limit-token"
)

// limitWorld is a fetchWorld with four callers and a trigger of the unit network.
type limitWorld struct {
	*fetchWorld

	// fire is the path that fires the trigger, and drift the one that starts a drift
	// check of the unit.
	fire, drift string
}

func newLimitWorld(t *testing.T) *limitWorld {
	t.Helper()

	tokens := map[string]identity.Principal{}
	for _, name := range append(strings.Fields(limitCallers), "operator") {
		tokens[name+limitTokenEnd] = identity.Principal{
			Subject: name, DisplayName: name, Admin: true, TokenID: "", TokenExpiresAt: time.Time{},
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
		}
	}

	tokens[runnerAdminToken] = tokens["operator"+limitTokenEnd]

	w := &limitWorld{fire: "", drift: "", fetchWorld: newFetchWorld(t,
		func(s *sqlite.Store) dustpan.Option { return dustpan.WithTriggerStore(s.Triggers(), s.TriggerLimits()) },
		func(s *sqlite.Store) dustpan.Option { return dustpan.WithDriftStore(s.DriftResults()) },
		func(*sqlite.Store) dustpan.Option {
			return dustpan.WithAuthenticator(tokenMapAuthenticator{tokens: tokens})
		},
	)}

	id := w.unitObject(t, "network").UnitID()
	storeGrant(t, w.st, "ada", access.RoleAdmin, identity.NamespaceObject("acme"))

	ns, err := w.st.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}

	var tr trigger.Trigger

	tr.ID, tr.Unit = "trg-limit", graph.Unit{Tool: "opentofu", Namespace: "acme", ID: id}
	tr.Kind, tr.Frequency.Preset, tr.Enabled = trigger.KindSchedule, "daily", true
	tr.LastSaver, tr.LastSaverID = "ada", "prn-ada"

	if err = w.st.Triggers().Put(t.Context(), tr, ns.Fence(), flowEntry("trigger:put")); err != nil {
		t.Fatal(err)
	}

	unit := "/api/dustpan/v1/namespaces/acme/units/" + id
	w.fire, w.drift = unit+"/triggers/trg-limit/fire", unit+"/drift-checks"

	return w
}

// refused starts a plan of who through path n times, on a ref that does not exist, and
// wants the answer of the Git host.
func (w *limitWorld) refused(t *testing.T, n int, who, path string) {
	t.Helper()

	for range n {
		w.want(t, who, path, http.StatusUnprocessableEntity, "job.ref-not-found")
	}
}

// limited starts a plan of who through path, and wants the answer of the limit.
func (w *limitWorld) limited(t *testing.T, who, path string) {
	t.Helper()
	w.want(t, who, path, http.StatusTooManyRequests, "job.source-limit")
}

func (w *limitWorld) want(t *testing.T, who, path string, status int, code string) {
	t.Helper()

	body := map[string]any{
		"location": map[string]string{"connection": w.connection, "repository": fetchRepo, "ref": goneRef},
	}
	if path == jobsPath {
		body["unit"], body["operation"] = map[string]string{"tool": "opentofu", "name": "network"}, "plan"
	}

	text, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}

	got, answer := w.do(t, http.MethodPost, path, "Bearer "+who+limitTokenEnd, string(text))
	if got != status || !strings.Contains(answer, `"`+code+`"`) {
		t.Fatalf("POST %s of %s = %d %s, want %d %s", path, who, got, answer, status, code)
	}
}

// TestJobStartLimitOfTheServer proves that the jobs API, the drift checks and the fire
// of a trigger share the counts of a caller and of a namespace. The refusals before
// the limit prove that each route asks the Git host.
func TestJobStartLimitOfTheServer(t *testing.T) {
	t.Parallel()

	const each = job.MaxFailedSourceStartsPerPrincipal

	for name, routes := range map[string]func(w *limitWorld) (first, second string){
		"jobs then fire":  func(w *limitWorld) (string, string) { return jobsPath, w.fire },
		"fire then jobs":  func(w *limitWorld) (string, string) { return w.fire, jobsPath },
		"jobs then drift": func(w *limitWorld) (string, string) { return jobsPath, w.drift },
		"drift then fire": func(w *limitWorld) (string, string) { return w.drift, w.fire },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newLimitWorld(t)
			first, second := routes(w)

			w.refused(t, each, "ada", first)
			w.limited(t, "ada", second)

			// The namespace: ada and bob use the first route, eve uses both.
			w.refused(t, each, "bob", first)
			w.refused(t, each/2, "eve", first)
			w.refused(t, each/2, "eve", second)
			w.limited(t, "joe", second)
			w.limited(t, "joe", first)

			w.wantOneJob(t)
		})
	}
}
