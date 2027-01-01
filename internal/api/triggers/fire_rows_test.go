package triggers_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/triggers"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// fireProbe changes only the result of one Get. The stored row remains valid.
type fireProbe struct {
	trigger.Store
	allowEverything
	*savers
	unitsPort

	at         int
	change     func(*trigger.Trigger)
	reads      int
	trace      string
	audit      recordingAudit
	manager    *trigger.Manager
	dispatcher trigger.Dispatcher
}

func (p *fireProbe) Get(ctx context.Context, ns namespace.Name, id trigger.ID) (trigger.Trigger, error) {
	p.trace += " get"
	p.reads++
	row, err := p.Store.Get(ctx, ns, id)
	if p.reads == p.at {
		if p.change == nil {
			return trigger.Trigger{}, errNoList
		}
		p.change(&row)
	}
	return row, err
}

func (p *fireProbe) Object(ctx context.Context, unit graph.Unit) (identity.Object, error) {
	p.trace += " object"
	return p.unitsPort.Object(ctx, unit)
}

func (p *fireProbe) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	p.trace += " grant"
	return nil
}

func (p *fireProbe) CheckStart(_ context.Context, row trigger.Trigger) error {
	p.trace += " saver:" + row.LastSaver
	return p.err
}

func (p *fireProbe) StartPlan(_ context.Context, actor job.Actor,
	unit graph.Unit, req trigger.PlanRequest,
) (job.ID, error) {
	p.trace += " start"
	if actor.Principal.Subject != ada || unit != unitNet() || req.Trigger != "trg-seed" ||
		req.Kind != trigger.KindSchedule {
		return "", errNotUsed
	}
	return "job-1", nil
}

func (p *fireProbe) setup(t *testing.T, auth identity.Authorizer) *triggers.Handler {
	t.Helper()
	r := newRig(t, auth)
	seed(r)
	p.Store, p.unitsPort, p.savers = r.store, unitsPort{inv: r.inv}, r.savers
	now := func() time.Time { return time.Unix(1_800_000_000, 0) }
	var err error
	p.dispatcher, err = trigger.NewDispatcher(trigger.DispatcherConfig{
		Follows: nil, Store: p, Starter: p, Savers: p, Units: p, Audit: &p.audit,
		Fences: fences{}, Versions: nil, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	p.manager, err = trigger.NewManager(trigger.ManagerConfig{
		Pools: r.pools, Records: nil, Tokens: nil, Store: p, Dispatcher: p.dispatcher, Authorizer: p, Savers: p,
		Units: p, Fences: fences{}, Limits: r.managerLimits, Now: now, NewID: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := rigConfig(r, r.parts)
	cfg.Store, cfg.Manager, cfg.Audit = p, p.manager, &p.audit
	h, err := triggers.NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func fireChanges() map[string]func(*trigger.Trigger) {
	return map[string]func(*trigger.Trigger){
		"namespace": func(row *trigger.Trigger) { row.Unit.Namespace = "canary" },
		"id":        func(row *trigger.Trigger) { row.ID = "trg-canary" },
		"unit":      func(row *trigger.Trigger) { row.Unit.ID = "unit-canary" },
		"tool":      func(row *trigger.Trigger) { row.Unit.Tool = "pulumi" },
		"kind": func(row *trigger.Trigger) {
			row.Kind = trigger.KindReviewRequestPush
			row.Frequency = trigger.Frequency{Preset: "", Cron: ""}
		},
	}
}

const (
	fireGet       = " get"
	fireGrant     = " grant"
	fireChecks    = fireGet + " object" + fireGrant + fireGrant + fireGet
	missingBody   = `{"message":"not found","code":404,"errorCode":"trigger.not-found"}` + "\n"
	failureBody   = `{"message":"internal error","code":500,"errorCode":"server.internal"}` + "\n"
	forbiddenBody = `{"message":"forbidden","code":403,"errorCode":"access.denied"}` + "\n"
	saverBody     = `{"message":"the person who saves the trigger needs a stored principal that holds the actions ` +
		`to change the unit and to start a plan on it, and to read the source unit of a follows trigger",` +
		`"code":403,"errorCode":"trigger.saver-denied"}` + "\n"
)

func TestFireReturnedRow(t *testing.T) {
	t.Parallel()
	for i, trace := range []string{fireGet, fireGet + fireGet, fireGet + fireChecks} {
		for name, change := range fireChanges() {
			if i == 0 && name == "kind" {
				continue
			}
			t.Run(fmt.Sprintf("read%d/%s", i+1, name), func(t *testing.T) {
				t.Parallel()
				var p fireProbe
				p.at, p.change = i+1, change
				h := p.setup(t, allowEverything{})
				w := serve(t, h, fireRequest("trg-seed"))
				if w.Code != http.StatusNotFound || w.Body.String() != missingBody || w.Header().Get("Location") != "" {
					t.Fatalf("response %d %q %v", w.Code, w.Body.String(), w.Header())
				}
				p.checkTrace(t, trace, 0)
			})
		}
	}
}

func fireRequest(id string) request {
	return request{
		method: http.MethodPost,
		path:   basePath + "/" + id + "/fire",
		token:  testToken,
		body:   "",
		header: nil,
	}
}

func (p *fireProbe) checkTrace(t *testing.T, want string, count int) {
	t.Helper()
	if got := p.audit.denied(); p.trace != want || len(got) != count {
		t.Fatalf("calls %q, audit %+v; want %q and %d entries", p.trace, got, want, count)
	}
}

// Direct callers have no HTTP target in their context.
func TestFireDirectRow(t *testing.T) {
	t.Parallel()
	for name, change := range fireChanges() {
		for _, layer := range []string{"manager", "manual", "reload"} {
			if layer != "reload" && name != "namespace" && name != "id" {
				continue
			}
			t.Run(layer+"/"+name, func(t *testing.T) {
				t.Parallel()
				var p fireProbe
				p.at, p.change = 1, change
				want := " get"
				if layer == "reload" {
					p.at, want = 2, fireChecks
				}
				p.setup(t, allowEverything{})
				p.checkDirect(t, layer)
				p.checkTrace(t, want, 0)
			})
		}
	}
}

func TestFireCurrentRow(t *testing.T) {
	t.Parallel()
	var p fireProbe
	h := p.setup(t, allowEverything{})
	w := serve(t, h, fireRequest("trg-seed"))
	if w.Code != http.StatusCreated || w.Header().Get("Location") != "/api/dustpan/v1/namespaces/acme/jobs/job-1" {
		t.Fatalf("response %d %q", w.Code, w.Body.String())
	}
	p.checkTrace(t, " get"+fireChecks+" saver:"+ada+" start", 0)
}

func TestFireReadFailure(t *testing.T) {
	t.Parallel()
	for i, trace := range []string{fireGet, fireGet + fireGet, fireGet + fireChecks} {
		var p fireProbe
		p.at = i + 1
		h := p.setup(t, allowEverything{})
		w := serve(t, h, fireRequest("trg-seed"))
		if w.Code != http.StatusInternalServerError || w.Body.String() != failureBody ||
			w.Header().Get("Location") != "" {
			t.Errorf("%d %q", w.Code, w.Body.String())
		}
		p.checkTrace(t, trace, 0)
	}
}

func TestFireDeniedBeforeRead(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"trg-seed", "trg-missing"} {
		var p fireProbe
		h := p.setup(t, newAuthorizer(string(identity.ActionNamespaceRead)+" acme",
			string(identity.ActionUnitRead)+" opentofu:acme/net"))
		w := serve(t, h, fireRequest(id))
		if w.Code != http.StatusForbidden || w.Body.String() != forbiddenBody || w.Header().Get("Location") != "" {
			t.Errorf("%d %q %+v", w.Code, w.Body.String(), p.audit.denied())
		}
		p.checkTrace(t, "", 1)
		p.checkDenial(t, "denied by policy on POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/"+
			"triggers/{trigger_id}/fire")
	}
}

func TestFireChangedSaver(t *testing.T) {
	t.Parallel()
	var p fireProbe
	h := p.setup(t, allowEverything{})
	p.at = 3
	p.change = func(row *trigger.Trigger) { row.LastSaver, row.LastSaverID = "bob", "prn-bob" }
	p.err = trigger.ErrSaverDenied
	w := serve(t, h, fireRequest("trg-seed"))
	if w.Code != http.StatusForbidden || w.Body.String() != saverBody || w.Header().Get("Location") != "" {
		t.Errorf("%d %q %+v", w.Code, w.Body.String(), p.audit.denied())
	}
	p.checkTrace(t, " get"+fireChecks+" saver:bob object", 1)
	p.checkDenial(t, "the last saver of the trigger no longer holds the actions of a start")
}

// TestFireUnreadSaver fires a trigger whose saver has a classification that the
// server cannot read. The caller gets the answer of a fault, and the refused
// start has one entry.
func TestFireUnreadSaver(t *testing.T) {
	t.Parallel()
	var p fireProbe
	h := p.setup(t, allowEverything{})
	p.at = 3
	p.change = func(row *trigger.Trigger) { row.LastSaver, row.LastSaverID = "bob", "prn-bob" }
	p.err = trigger.ErrSaverUnread
	w := serve(t, h, fireRequest("trg-seed"))
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "classification") {
		t.Errorf("%d %q, want the answer of a fault", w.Code, w.Body.String())
	}
	p.checkTrace(t, " get"+fireChecks+" saver:bob object", 1)
	p.checkDenial(t, "the classification of the last saver of the trigger cannot be read")
}

func (p *fireProbe) checkDenial(t *testing.T, reason string) {
	t.Helper()
	entry := p.audit.denied()[0]
	if entry.Outcome != audit.OutcomeDenied || entry.Namespace != "acme" || entry.ObjectID != netID ||
		entry.Object != "opentofu:acme/net" || entry.Action != string(trigger.StartAction) ||
		entry.Subject != ada || entry.Reason != reason {
		t.Fatalf("unexpected denial %+v", entry)
	}
}

func (p *fireProbe) checkDirect(t *testing.T, layer string) {
	t.Helper()
	ctx := t.Context()
	caller, err := (tokenAuthenticator{}).AuthenticateToken(ctx, testToken)
	if err != nil {
		t.Fatal(err)
	}
	var id job.ID
	if layer == "manual" {
		var actor job.Actor
		actor.Principal = caller
		var req trigger.ManualRequest
		req.Namespace, req.Trigger, req.Now = "acme", "trg-seed", time.Unix(1_800_000_000, 0)
		id, err = p.dispatcher.Manual(ctx, actor, req)
	} else {
		var input trigger.FireInput
		id, err = p.manager.Fire(ctx, caller, "acme", "trg-seed", input)
	}
	if id != "" || !errors.Is(err, trigger.ErrNotFound) || err.Error() != trigger.ErrNotFound.Error() {
		t.Fatalf("id %q, error %v", id, err)
	}
}

func TestFireDisabledOnReload(t *testing.T) {
	t.Parallel()
	var p fireProbe
	p.at = 3
	p.change = func(row *trigger.Trigger) { row.Enabled = false }
	h := p.setup(t, allowEverything{})
	w := serve(t, h, fireRequest("trg-seed"))
	const body = `{"message":"the trigger is off: switch it on before you fire it","code":409,` +
		`"errorCode":"trigger.disabled"}` + "\n"
	if w.Code != http.StatusConflict || w.Body.String() != body || w.Header().Get("Location") != "" {
		t.Fatalf("response %d %q", w.Code, w.Body.String())
	}
	p.checkTrace(t, " get"+fireChecks, 0)
}
