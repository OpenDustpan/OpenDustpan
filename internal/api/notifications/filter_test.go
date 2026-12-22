package notifications_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// makeWorkspace makes the workspace name in ns through the store of the
// fixture and returns its stable ID.
func (f fixture) makeWorkspace(t *testing.T, ns namespace.Name, name string) string {
	t.Helper()

	n, err := f.store.GetNamespace(t.Context(), ns)
	if err != nil {
		t.Fatalf("read namespace %s: %v", ns, err)
	}

	at := time.UnixMilli(1_700_000_000_000).UTC()
	w := workspace.Workspace{
		NamespaceID: "", InCollection: false, CreatedAt: at, UpdatedAt: at,
		Lock:        workspace.Lock{TokenID: "", JobID: "", LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""},
		LastRelease: workspace.NoRelease(), ID: workspace.ID(ident.NewID("ws-")),
		Ref: workspace.Ref{Namespace: ns, Name: workspace.Name(name)}, Revision: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
		Origin:    identity.StateOrigin{Job: "", Commit: ""},
	}

	if err = f.store.CreateWorkspace(t.Context(), w, n.Fence()); err != nil {
		t.Fatalf("make workspace %s/%s: %v", ns, name, err)
	}

	return w.ID.String()
}

// TestSubscriptionFilterByStableID shows the user path: an entry names a unit
// by its stable ID, the answer shows the reference of the unit, and a tool
// selects each unit of the tool.
func TestSubscriptionFilterByStableID(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sink := f.makeWebhook(t)
	unit := f.makeWorkspace(t, "acme", "network")

	got := f.do(t, send("admin", http.MethodPost, subscriptionsBase, `{"sink":"`+sink.ID+
		`","filter":{"objects":[{"kind":"unit","id":"`+unit+`"},{"kind":"settings"}],"tools":["pulumi"]}}`))
	wantCode(t, "create", got, http.StatusCreated)

	sub := decode[subscriptionWire](t, got)
	objects := sub.Filter.Objects

	if len(objects) != 2 || objects[0].ID != unit || objects[0].Reference != "opentofu:acme/network" ||
		objects[1].Kind != "settings" || len(sub.Filter.Tools) != 1 || sub.Filter.Tools[0] != "pulumi" {
		t.Fatalf("filter = %+v, want the unit by ID with its reference, the settings and the tool pulumi", sub.Filter)
	}
}

// TestSubscriptionFilterRefusals is the hostile table of the handler: an entry
// with a name, a pattern or an ID of another namespace never reaches the
// store. An ID that the namespace does not hold answers 404 with no word of
// the other namespace, and writes a denial entry.
func TestSubscriptionFilterRefusals(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sink := f.makeWebhook(t)
	foreign := f.makeWorkspace(t, "other", "payments")
	body := func(filter string) string { return `{"sink":"` + sink.ID + `","filter":` + filter + `}` }

	tests := []struct {
		name   string
		filter string
		status int
		code   string
		text   string
	}{
		{
			"a pattern", `{"objects":["opentofu:acme/*"]}`, http.StatusBadRequest, errcode.SinkSubscriptionInvalid,
			"filter.tools",
		},
		{
			"a unit reference", `{"objects":["opentofu:acme/network"]}`, http.StatusBadRequest,
			errcode.SinkSubscriptionInvalid, "stable ID",
		},
		{
			"a name in place of an ID", `{"objects":[{"kind":"unit","id":"network"}]}`, http.StatusBadRequest,
			errcode.SinkSubscriptionInvalid, "stk- or ws-",
		},
		{
			"a reference in place of an ID", `{"objects":[{"kind":"unit","id":"opentofu:acme/network"}]}`,
			http.StatusBadRequest, errcode.SinkSubscriptionInvalid, "stk- or ws-",
		},
		{
			"a collection name", `{"objects":[{"kind":"collection","id":"core"}]}`, http.StatusBadRequest,
			errcode.SinkSubscriptionInvalid, "col-",
		},
		{
			"an unknown kind", `{"objects":[{"kind":"tool","id":"opentofu"}]}`, http.StatusBadRequest,
			errcode.SinkSubscriptionInvalid, "unit, collection or settings",
		},
		{
			"no kind", `{"objects":[{"id":"ws-a1"}]}`, http.StatusBadRequest, errcode.SinkSubscriptionInvalid,
			"unit, collection or settings",
		},
		{
			"an unknown field of an entry", `{"objects":[{"kind":"unit","id":"ws-a1","name":"network"}]}`,
			http.StatusBadRequest, errcode.RequestBodyInvalid, "",
		},
		{
			"an unknown tool", `{"tools":["terraform"]}`, http.StatusBadRequest, errcode.SinkSubscriptionInvalid,
			"opentofu or pulumi",
		},
		{
			"a tool label", `{"tools":["OpenTofu"]}`, http.StatusBadRequest, errcode.SinkSubscriptionInvalid,
			"opentofu or pulumi",
		},
		{
			"a unit of another namespace", `{"objects":[{"kind":"unit","id":"` + foreign + `"}]}`,
			http.StatusNotFound, errcode.SinkSubscriptionObjectNotFound, "",
		},
		{
			"an unknown unit ID", `{"objects":[{"kind":"unit","id":"ws-aaaaaaaaaaaaaaaaaaaa"}]}`,
			http.StatusNotFound, errcode.SinkSubscriptionObjectNotFound, "",
		},
		{
			"an unknown collection ID", `{"objects":[{"kind":"collection","id":"col-aaaaaaaaaaaaaaaaaaaa"}]}`,
			http.StatusNotFound, errcode.SinkSubscriptionObjectNotFound, "",
		},
	}

	// The cases run one after the other, so the checks below see all of
	// their writes.
	for _, tc := range tests {
		wantFilterRefusal(t, f, tc.name, send("admin", http.MethodPost, subscriptionsBase, body(tc.filter)),
			filterRefusal{status: tc.status, code: tc.code, text: tc.text})
	}

	wantNoFilterWrite(t, f)
}

// filterRefusal is the answer that a refused filter must have.
type filterRefusal struct {
	status int
	code   string
	text   string
}

// wantFilterRefusal sends req and checks its answer.
func wantFilterRefusal(t *testing.T, f fixture, name string, req request, want filterRefusal) {
	t.Helper()

	got := f.do(t, req)
	wantCode(t, name, got, want.status)
	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, want.status, []byte(got.body),
		errcodetest.Want{Code: want.code, Args: nil, RequestBody: []byte(req.body)})

	if !strings.Contains(got.body, want.text) {
		t.Errorf("%s: answer %s does not hold %q", name, got.body, want.text)
	}

	if strings.Contains(got.body, "other") || strings.Contains(got.body, "payments") {
		t.Errorf("%s: answer %q names the other namespace or its unit", name, got.body)
	}
}

// wantNoFilterWrite checks that the refusals stored no subscription and wrote
// a denial entry for a filter entry that the namespace does not hold.
func wantNoFilterWrite(t *testing.T, f fixture) {
	t.Helper()

	if subs := f.storedSubscriptions(t); len(subs) != 0 {
		t.Errorf("stored %d subscriptions, want none", len(subs))
	}

	denied := 0

	entries := f.entries(t)
	for i := range entries {
		e := &entries[i]
		if e.Outcome == audit.OutcomeDenied && strings.Contains(e.Reason, "does not hold") {
			denied++
		}
	}

	// The denial limiter keeps one entry for a repeated refusal of one
	// caller, action and object in its window.
	if denied == 0 {
		t.Error("no denial entry for a filter entry that the namespace does not hold")
	}
}

// TestSubscriptionFilterHidesUnreadableUnits is the hostile table of the
// handler for a unit that the caller cannot read: a write that names it
// answers as for an unknown ID, stores nothing and writes a denial entry, and
// a read shows no reference for it. Remove the read check of the service and
// the write stores the unit, and the read shows its name.
func TestSubscriptionFilterHidesUnreadableUnits(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sink := f.makeWebhook(t)
	unit := f.makeWorkspace(t, "acme", "network")
	body := `{"sink":"` + sink.ID + `","filter":{"objects":[{"kind":"unit","id":"` + unit + `"}]}}`

	got := f.do(t, send("nounits", http.MethodPost, subscriptionsBase, body))
	wantCode(t, "create by a caller who cannot read the unit", got, http.StatusNotFound)
	errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, http.StatusNotFound, []byte(got.body),
		errcodetest.Want{Code: errcode.SinkSubscriptionObjectNotFound, Args: nil, RequestBody: []byte(body)})

	if strings.Contains(got.body, "network") {
		t.Errorf("answer %q names the unit that the caller cannot read", got.body)
	}

	if subs := f.storedSubscriptions(t); len(subs) != 0 {
		t.Fatalf("stored %d subscriptions, want none", len(subs))
	}

	denied := false

	entries := f.entries(t)
	for i := range entries {
		if entries[i].Outcome == audit.OutcomeDenied && strings.Contains(entries[i].Reason, "cannot read") {
			denied = true
		}
	}

	if !denied {
		t.Error("no denial entry for a filter entry that the caller cannot read")
	}

	got = f.do(t, send("admin", http.MethodPost, subscriptionsBase, body))
	wantCode(t, "create by a caller who can read the unit", got, http.StatusCreated)
	made := decode[subscriptionWire](t, got)

	for _, path := range []string{subscriptionsBase, subscriptionsBase + "/" + made.ID} {
		got = f.do(t, send("nounits", http.MethodGet, path, ""))
		wantCode(t, "read "+path, got, http.StatusOK)

		if strings.Contains(got.body, "network") {
			t.Errorf("read %s: answer %q names the unit that the caller cannot read", path, got.body)
		}

		if !strings.Contains(got.body, unit) {
			t.Errorf("read %s: answer %q does not keep the entry of the unit", path, got.body)
		}
	}

	got = f.do(t, send("admin", http.MethodGet, subscriptionsBase+"/"+made.ID, ""))
	if !strings.Contains(got.body, "opentofu:acme/network") {
		t.Errorf("read by a caller who can read the unit: answer %q has no reference", got.body)
	}
}
