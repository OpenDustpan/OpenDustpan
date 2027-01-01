package profile_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/api/apidesc/headertest"
	apiprofile "opendustpan.org/opendustpan/internal/api/profile"
	"opendustpan.org/opendustpan/internal/profileattachsvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare/outputsharetest"
	"opendustpan.org/opendustpan/pkg/profile"
)

const attachBase = "/api/dustpan/v1/namespaces/acme/profile-attachments"

type attachedObjectWire struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

type attachmentWire struct {
	ID        string             `json:"id"`
	Profile   string             `json:"profile"`
	Authority string             `json:"authority"`
	Tag       string             `json:"tag"`
	ETag      string             `json:"etag"`
	Object    attachedObjectWire `json:"object"`
	Position  int                `json:"position"`
}

type attachmentPageWire struct {
	Attachments []attachmentWire `json:"attachments"`
	Next        string           `json:"nextPageToken"`
}

// newUnit makes an OpenTofu workspace in acme.
func (f fixture) newUnit(t *testing.T, name string) identity.Object {
	t.Helper()

	var h outputsharetest.Harness

	h.Namespace = func(t *testing.T, ns string) namespace.Fence {
		t.Helper()

		n, err := f.store.GetNamespace(t.Context(), namespace.Name(ns))
		if err != nil {
			t.Fatal(err)
		}

		return n.Fence()
	}

	return outputsharetest.WithUnits(h, f.store).Unit(t, outputsharetest.ToolOpenTofu, "acme", name, "").Unit
}

func attachJSON(t *testing.T, prof, kind, id string, position int) string {
	t.Helper()

	return jsonString(t, map[string]any{
		"profile": prof, "object": map[string]string{"kind": kind, "id": id}, "position": position,
	})
}

func decode[T any](t *testing.T, got response, code int) T {
	t.Helper()

	var out T

	if got.code != code {
		t.Fatalf("answer = %d %s, want %d", got.code, got.body, code)
	}

	if err := json.Unmarshal([]byte(got.body), &out); err != nil {
		t.Fatal(err)
	}

	return out
}

func TestAttachmentLifecycle(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.create(t, "payments/aws", minimalDoc)
	unit := f.newUnit(t, "web")

	made := f.do(t, send("admin", http.MethodPost, attachBase,
		attachJSON(t, "payments/aws", "unit", unit.UnitID(), 1)))
	a := decode[attachmentWire](t, made, http.StatusCreated)

	if a.Profile != p.ID || a.Object.ID != unit.UnitID() || a.Object.Name != unit.String() || a.Tag != "latest" ||
		a.Authority != "prn-admin" || a.ETag == "" || made.header.Get("ETag") != a.ETag {
		t.Fatalf("attachment = %+v, header ETag %q", a, made.header.Get("ETag"))
	}

	if got := f.do(t, get("reader", attachBase+"/"+a.ID)); got.body != made.body {
		t.Errorf("read = %d %s, want the answer of the attach", got.code, got.body)
	}

	inUse := f.do(t, send("admin", http.MethodDelete, base+"/"+p.ID, ""))
	if inUse.code != http.StatusConflict || !strings.Contains(inUse.body, "profile.in-use") {
		t.Errorf("delete of the attached profile = %d %s, want 409 profile.in-use", inUse.code, inUse.body)
	}

	path := attachBase + "/" + a.ID
	wantCode(t, "re-authorize without If-Match",
		f.do(t, send("admin", http.MethodPost, path+"/reauthorize", "")), http.StatusPreconditionRequired)

	next := decode[attachmentWire](t, f.do(t,
		send("admin", http.MethodPost, path+"/reauthorize", "").withHeader("If-Match", a.ETag)), http.StatusOK)
	if next.ETag == a.ETag {
		t.Errorf("ETag after a re-authorize = %s, want a new one", next.ETag)
	}

	wantCode(t, "detach without If-Match", f.do(t, send("admin", http.MethodDelete, path, "")),
		http.StatusPreconditionRequired)

	wantStaleRefused(t, f, a, next)
	wantCode(t, "detach", f.do(t, send("admin", http.MethodDelete, path, "").withHeader("If-Match", next.ETag)),
		http.StatusNoContent)
	wantCode(t, "read after the detach", f.do(t, get("reader", path)), http.StatusNotFound)
}

// wantStaleRefused proves that a detach needs the ETag of the attachment now.
func wantStaleRefused(t *testing.T, f fixture, a, next attachmentWire) {
	t.Helper()

	path := attachBase + "/" + a.ID

	for name, tag := range map[string]string{
		"stale": a.ETag, "weak": "W/" + next.ETag, "any": "*", "other attachment": `"pat-other.2"`,
		"no quotes": strings.Trim(next.ETag, `"`), "version 0": `"` + a.ID + `.0"`,
	} {
		wantCode(t, "detach with the ETag "+name,
			f.do(t, send("admin", http.MethodDelete, path, "").withHeader("If-Match", tag)),
			http.StatusPreconditionFailed)
		wantCode(t, "re-authorize with the ETag "+name,
			f.do(t, send("admin", http.MethodPost, path+"/reauthorize", "").withHeader("If-Match", tag)),
			http.StatusPreconditionFailed)
	}
}

func TestAttachmentListPages(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	for i, name := range []string{"a", "b", "c"} {
		f.create(t, name, minimalDoc)
		wantCode(t, "attach "+name,
			f.do(t, send("admin", http.MethodPost, attachBase, attachJSON(t, name, "namespace", "", i+1))),
			http.StatusCreated)
	}

	seen := map[string]bool{}
	next := ""

	for range 4 {
		page := decode[attachmentPageWire](t,
			f.do(t, get("reader", attachBase+"?pageSize=2&pageToken="+next)), http.StatusOK)
		for _, a := range page.Attachments {
			seen[a.Profile] = true
		}

		if next = page.Next; next == "" {
			break
		}

		wantCode(t, "token of another query", f.do(t, get("reader", attachBase+"?profile=a&pageToken="+next)),
			http.StatusBadRequest)
	}

	if len(seen) != 3 || next != "" {
		t.Errorf("pages hold %d profiles, last token %q, want 3 and none", len(seen), next)
	}

	one := decode[attachmentPageWire](t, f.do(t, get("reader", attachBase+"?profile=b")), http.StatusOK)
	if len(one.Attachments) != 1 {
		t.Errorf("list of the profile b = %+v, want 1", one)
	}

	for _, q := range []string{"pageSize=0", "pageSize=101", "pageSize=x", "pageToken=x", "profile=UP", "unit=a%27b"} {
		wantCode(t, "list with "+q, f.do(t, get("reader", attachBase+"?"+q)), http.StatusBadRequest)
	}
}

// TestAttachHostile sends each malformed body and path. Nothing is stored.
func TestAttachHostile(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.create(t, "aws", minimalDoc)
	unit := f.newUnit(t, "web").UnitID()

	for name, row := range map[string]struct {
		body string
		want int
	}{
		"empty":            {"", http.StatusBadRequest},
		"not JSON":         {"{", http.StatusBadRequest},
		"two objects":      {attachJSON(t, "aws", "unit", unit, 1) + "{}", http.StatusBadRequest},
		"unknown field":    {`{"profile":"aws","authorityID":"prn-root"}`, http.StatusBadRequest},
		"long":             {`{"reason":"` + strings.Repeat("a", 5<<10) + `"}`, http.StatusBadRequest},
		"path as a name":   {attachJSON(t, "/etc/aws", "unit", unit, 1), http.StatusBadRequest},
		"unknown kind":     {attachJSON(t, "aws", "server", unit, 1), http.StatusBadRequest},
		"SQL in the ID":    {attachJSON(t, "aws", "unit", "ws-1' OR 1=1", 1), http.StatusBadRequest},
		"position 0":       {attachJSON(t, "aws", "unit", unit, 0), http.StatusBadRequest},
		"position 101":     {attachJSON(t, "aws", "unit", unit, 101), http.StatusBadRequest},
		"bad tag":          {`{"profile":"aws","object":{"kind":"namespace"},"tag":"a b","position":1}`, http.StatusBadRequest},
		"unknown tag":      {`{"profile":"aws","object":{"kind":"namespace"},"tag":"none","position":1}`, http.StatusNotFound},
		"unknown profile":  {attachJSON(t, "none", "unit", unit, 1), http.StatusNotFound},
		"unknown unit":     {attachJSON(t, "aws", "unit", "ws-none", 1), http.StatusNotFound},
		"CR LF in a cause": {`{"profile":"aws","object":{"kind":"namespace"},"position":1,"reason":"a\r\nb"}`, http.StatusBadRequest},
	} {
		wantCode(t, name, f.do(t, send("admin", http.MethodPost, attachBase, row.body)), row.want)
	}

	wantCode(t, "bad attachment ID", f.do(t, get("reader", attachBase+"/prf-x")), http.StatusBadRequest)

	page := decode[attachmentPageWire](t, f.do(t, get("reader", attachBase)), http.StatusOK)
	if len(page.Attachments) != 0 {
		t.Errorf("attachments = %+v, want none", page.Attachments)
	}
}

// TestAttachReplayNeedsTheActions proves that a caller who lost any action of
// an attach gets 403 for a replay, and not the stored answer.
func TestAttachReplayNeedsTheActions(t *testing.T) {
	t.Parallel()

	for _, lost := range []identity.Action{
		identity.ActionProfileAttach, identity.ActionProfileOpen, identity.ActionUnitManage,
	} {
		t.Run(string(lost), func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.create(t, "aws", minimalDoc)
			call := keyed(send("admin", http.MethodPost, attachBase, attachJSON(t, "aws", "namespace", "", 1)), "k1")

			first := f.do(t, call)
			wantCode(t, "attach", first, http.StatusCreated)

			again := f.do(t, call)
			if again.body != first.body || again.header.Get("Idempotent-Replayed") != "true" {
				t.Fatalf("replay = %d %s, want the first answer", again.code, again.body)
			}

			f.denied[lost] = true

			wantCode(t, "replay without "+string(lost), f.do(t, call), http.StatusForbidden)
		})
	}
}

// TestReauthorizeReplayWithNoTag proves that a replay needs the actions on the
// imports also after the tag of the attachment is gone.
func TestReauthorizeReplayWithNoTag(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.create(t, "aws", minimalDoc)
	tag := base + "/" + p.ID + "/tags/stable"
	wantCode(t, "set the tag", f.do(t, send("admin", http.MethodPut, tag, `{"revision":1}`)), http.StatusOK)

	a := decode[attachmentWire](t, f.do(t, send("admin", http.MethodPost, attachBase,
		`{"profile":"aws","object":{"kind":"namespace"},"tag":"stable","position":1}`)), http.StatusCreated)
	call := keyed(send("admin", http.MethodPost, attachBase+"/"+a.ID+"/reauthorize", ""), "k1").
		withHeader("If-Match", a.ETag)
	wantCode(t, "re-authorize", f.do(t, call), http.StatusOK)
	wantCode(t, "replay", f.do(t, call), http.StatusOK)

	wantCode(t, "delete the tag", f.do(t, send("admin", http.MethodDelete, tag, "")), http.StatusNoContent)
	wantCode(t, "replay with no tag", f.do(t, call), http.StatusNotFound)
}

// exactAuthz allows the actions on the objects that it holds, and no other.
type exactAuthz struct{ allow map[string]bool }

func (a exactAuthz) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if a.allow[string(action)+" "+obj.String()] {
		return nil
	}

	return &identity.DeniedError{Subject: p.Subject, Action: action, Object: obj}
}

func (exactAuthz) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// TestAttachWithGrantsOnTheObjects proves that each route checks the profile and
// the unit, and not the namespace.
func TestAttachWithGrantsOnTheObjects(t *testing.T) {
	t.Parallel()

	parts := newFixtureParts(t)
	allow := map[string]bool{}
	whole := identity.NamespaceObject("acme").String()
	allow[string(write)+" "+whole], allow[string(open)+" "+whole] = true, true
	parts.authz, parts.denied = exactAuthz{allow: allow}, map[identity.Action]bool{}

	f := buildFixtureOn(t, parts, noMiddleware, nil)
	p := f.create(t, "aws", minimalDoc)
	unit := f.newUnit(t, "web")

	clear(allow)

	obj, err := profile.ObjectOf("acme", profile.ID(p.ID))
	if err != nil {
		t.Fatal(err)
	}

	for _, action := range []identity.Action{identity.ActionProfileAttach, open, read} {
		allow[string(action)+" "+obj.String()] = true
	}

	allow[string(identity.ActionUnitManage)+" "+unit.String()] = true

	a := decode[attachmentWire](t, f.do(t, send("admin", http.MethodPost, attachBase,
		attachJSON(t, "aws", "unit", unit.UnitID(), 1))), http.StatusCreated)
	path := attachBase + "/" + a.ID
	wantCode(t, "read", f.do(t, get("admin", path)), http.StatusOK)

	next := decode[attachmentWire](t, f.do(t,
		send("admin", http.MethodPost, path+"/reauthorize", "").withHeader("If-Match", a.ETag)), http.StatusOK)
	wantCode(t, "detach",
		f.do(t, send("admin", http.MethodDelete, path, "").withHeader("If-Match", next.ETag)), http.StatusNoContent)
}

// TestAttachWithoutPrincipal proves the code of a caller that cannot be an
// authority.
func TestAttachWithoutPrincipal(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.create(t, "aws", minimalDoc)

	got := f.do(t, send("bootstrap", http.MethodPost, attachBase, attachJSON(t, "aws", "namespace", "", 1)))
	if got.code != http.StatusForbidden || !strings.Contains(got.body, "profile.attachment-authority") {
		t.Errorf("attach = %d %s, want 403 profile.attachment-authority", got.code, got.body)
	}
}

// lostAudit is an audit log whose database does not answer.
type lostAudit struct{ audit.Store }

var errDatabase = errors.New("connection to host=db.internal failed")

func (lostAudit) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errDatabase
}

// TestAttachWithoutPrincipalHidesTheDatabase proves that the answer holds no text of
// the audit log that fails.
func TestAttachWithoutPrincipalHidesTheDatabase(t *testing.T) {
	t.Parallel()

	var log bytes.Buffer

	f := buildFixtureWith(t, noMiddleware,
		func(cfg *apiprofile.Config, store *sqlite.Store, _ *namespace.Service) {
			cfg.Attachments = testAttachments(t, store, lostAudit{Store: store}, cfg.Profiles, cfg.Authorizer)
			cfg.Logger = slog.New(slog.NewJSONHandler(&log, nil))
		})
	f.create(t, "aws", minimalDoc)

	got := f.do(t, send("bootstrap", http.MethodPost, attachBase, attachJSON(t, "aws", "namespace", "", 1)))
	if got.code != http.StatusForbidden || !strings.Contains(got.body, "profile.attachment-authority") ||
		strings.Contains(got.body, "db.internal") {
		t.Errorf("attach = %d %s, want the fixed text", got.code, got.body)
	}

	// The operator needs a trace of the lost entry, with no text of the database.
	if text := log.String(); !strings.Contains(text, `"op":"audit.append"`) || strings.Contains(text, `"status":500`) ||
		strings.Contains(text, "db.internal") {
		t.Errorf("log = %s, want one line for the lost audit entry", text)
	}
}

// TestRefusalDoesNotTellThatAProfileExists compares the whole answers for a
// profile that exists and for one that does not.
func TestRefusalDoesNotTellThatAProfileExists(t *testing.T) {
	t.Parallel()

	parts := newFixtureParts(t)
	allow := map[string]bool{}
	whole := identity.NamespaceObject("acme").String()
	allow[string(write)+" "+whole], allow[string(open)+" "+whole] = true, true
	parts.authz, parts.denied = exactAuthz{allow: allow}, map[identity.Action]bool{}

	f := buildFixtureOn(t, parts, noMiddleware, nil)
	f.create(t, "aws", minimalDoc)
	clear(allow)

	for name, call := range map[string]func(string) response{
		"read": func(name string) response { return f.do(t, get("reader", base+"/"+name)) },
		"attach": func(name string) response {
			return f.do(t, send("reader", http.MethodPost, attachBase, attachJSON(t, name, "namespace", "", 1)))
		},
	} {
		there, gone := call("aws"), call("gcp")
		if there.code != http.StatusForbidden || there.code != gone.code || there.body != gone.body {
			t.Errorf("%s = %d %s for a profile, %d %s for none, want one answer",
				name, there.code, there.body, gone.code, gone.body)
		}
	}
}

// TestAttachDenialIsRecorded proves that a refusal of the route writes one
// audit entry in the namespace.
func TestAttachDenialIsRecorded(t *testing.T) {
	t.Parallel()

	f := buildFixtureWith(t, noMiddleware,
		func(cfg *apiprofile.Config, store *sqlite.Store, spaces *namespace.Service) {
			cfg.Audit, cfg.Namespaces = store, spaces
		})
	f.create(t, "aws", minimalDoc)

	wantCode(t, "attach by a reader",
		f.do(t, send("reader", http.MethodPost, attachBase, attachJSON(t, "aws", "namespace", "", 1))),
		http.StatusForbidden)

	list, err := f.store.List(t.Context(), "acme", audit.Page{Size: 50, Before: 0})
	if err != nil {
		t.Fatal(err)
	}

	denied := 0

	for i := range list.Entries {
		if e := &list.Entries[i]; e.Outcome == audit.OutcomeDenied && e.Action == string(identity.ActionProfileAttach) {
			denied++
		}
	}

	if denied != 1 {
		t.Errorf("denied entries = %d, want 1", denied)
	}
}

// testPrincipals gives each subject a stable ID, and none to "bootstrap".
type testPrincipals struct{}

func (testPrincipals) IDOf(_ context.Context, subject string) (string, error) {
	if subject == "bootstrap" {
		return "", nil
	}

	return "prn-" + strings.NewReplacer(":", "-", ",", "-").Replace(subject), nil
}

// testAttachments returns the attachment service over the store.
func testAttachments(
	t *testing.T, store *sqlite.Store, log audit.Store, profiles *profile.Service, authz identity.Authorizer,
) *profileattachsvc.Service {
	t.Helper()

	objects, err := profileattachsvc.NewStoreObjects(store, store)
	if err != nil {
		t.Fatal(err)
	}

	svc, err := profileattachsvc.New(profileattachsvc.Config{
		Attachments: store.ProfileAttachments(), Profiles: store.Profiles(), Reads: profiles, Objects: objects,
		Principals: testPrincipals{}, Namespaces: store, Audit: log, Authorizer: authz, Now: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	return svc
}

// attachmentHeaderScenarios returns the scenarios of the attachment routes.
// probe sends a request, and fresh creates a profile and returns its path.
func attachmentHeaderScenarios(
	f fixture, probe func(t *testing.T, method, target, body, etag string) headertest.Probe,
	fresh func(t *testing.T) (string, string),
) map[string]headertest.Scenario {
	var positions atomic.Int64

	body := func(t *testing.T) string {
		t.Helper()

		path, _ := fresh(t)

		return attachJSON(t, strings.TrimPrefix(path, base+"/"), "namespace", "", int(positions.Add(1)))
	}
	attached := func(t *testing.T) (string, string) {
		t.Helper()

		a := decode[attachmentWire](t, f.do(t, send("admin", http.MethodPost, attachBase, body(t))), http.StatusCreated)

		return attachBase + "/" + a.ID, a.ETag
	}

	return map[string]headertest.Scenario{
		"listProfileAttachments": func(t *testing.T) headertest.Probe {
			t.Helper()

			return probe(t, http.MethodGet, attachBase, "", "")
		},
		"attachProfile": func(t *testing.T) headertest.Probe {
			t.Helper()

			return probe(t, http.MethodPost, attachBase, body(t), "")
		},
		"getProfileAttachment": func(t *testing.T) headertest.Probe {
			t.Helper()

			path, etag := attached(t)

			return probe(t, http.MethodGet, path, "", etag)
		},
		"detachProfile": func(t *testing.T) headertest.Probe {
			t.Helper()

			path, etag := attached(t)

			return probe(t, http.MethodDelete, path, "", etag)
		},
		"reauthorizeProfileAttachment": func(t *testing.T) headertest.Probe {
			t.Helper()

			path, etag := attached(t)

			return probe(t, http.MethodPost, path+"/reauthorize", "", etag)
		},
	}
}
