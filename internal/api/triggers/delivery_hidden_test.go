package triggers_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/api/triggers"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
)

const (
	missingDetail = `{"message":"not found","code":404,"errorCode":"trigger.not-found"}`
	detailPath    = basePath + "/trg-follows"
	sourceRead    = "unit:read pulumi:acme/app"
	targetRead    = "unit:read opentofu:acme/net"
	followsStart  = `{"id":"trg-follows","namespace":"acme","unit":{"id":"ws-1","tool":"OpenTofu","name":"net"},` +
		`"kind":"follows","source":`
	followsEnd    = `,"enabled":true,"lastSaver":"user:ada","needsNewSave":false`
	unnamedSource = `{"id":"ws-2","tool":"Pulumi","name":""}`
	hiddenEnd     = followsEnd + `,"deliveryHidden":true}`
)

type sourceChecks struct {
	*recordingAuthorizer

	fail bool
}

func (a sourceChecks) Authorize(
	ctx context.Context,
	p identity.Principal,
	action identity.Action,
	obj identity.Object,
) error {
	err := a.recordingAuthorizer.Authorize(ctx, p, action, obj)
	if a.fail && action == identity.ActionUnitRead && obj.String() == "pulumi:acme/app" {
		return errDatabaseDown
	}
	return err
}

// Probe gives the answer of Authorize for a part of an answer that the caller
// did not ask for, and keeps no refusal.
func (a sourceChecks) Probe(
	ctx context.Context,
	p identity.Principal,
	action identity.Action,
	obj identity.Object,
) error {
	err := a.recordingAuthorizer.Probe(ctx, p, action, obj)
	if a.fail && action == identity.ActionUnitRead && obj.String() == "pulumi:acme/app" {
		return errDatabaseDown
	}
	return err
}

type detailCase struct {
	name, path, deny                   string
	source                             graph.Unit
	fail                               bool
	status, checks, resolutions, names int
	body                               string
}

// TestTriggerDeliveryHidden counts the resolution for CanRead separately from
// the read of the name. The API has no delivery lookup yet.
func TestTriggerDeliveryHidden(t *testing.T) {
	t.Parallel()
	app := graphUnit("pulumi", appID)
	hidden := followsStart + unnamedSource + hiddenEnd
	visible := followsStart + `{"id":"ws-2","tool":"Pulumi","name":"app"}` + followsEnd + "}"
	foreign := graphUnit("opentofu", otherID)
	foreign.Namespace = "other"
	for _, tc := range []detailCase{
		{"denied", detailPath, sourceRead, app, false, 200, 1, 1, 0, hidden},
		{"allowed", detailPath, "", app, false, 200, 1, 1, 1, visible},
		{"failed check", detailPath, "", app, true, 200, 1, 1, 0, hidden},
		{"list denied", basePath, sourceRead, app, false, 200, 1, 1, 0, `{"triggers":[` + followsStart + unnamedSource + followsEnd + `}]}`},
		{"list allowed", basePath, "", app, false, 200, 1, 1, 1, `{"triggers":[` + visible + `]}`},
		{
			"missing", detailPath, "", graphUnit("pulumi", "ws-gone"), false, 200, 0, 1, 0,
			followsStart + `{"id":"ws-gone","tool":"Pulumi","name":""}` + hiddenEnd,
		},
		{
			"foreign inventory", detailPath, "", graphUnit("opentofu", otherID), false, 200, 0, 1, 0,
			followsStart + `{"id":"ws-9","tool":"OpenTofu","name":""}` + hiddenEnd,
		},
		{
			"wrong tool", detailPath, "", graphUnit("opentofu", appID), false, 200, 0, 1, 0,
			followsStart + `{"id":"ws-2","tool":"OpenTofu","name":""}` + hiddenEnd,
		},
		{"foreign row", detailPath, "", foreign, false, 404, 0, 0, 0, missingDetail},
		{"invalid ID", detailPath, "", graphUnit("pulumi", "bad/canary"), false, 404, 0, 0, 0, missingDetail},
		{"target denied", detailPath, targetRead, app, false, 404, 0, 0, 0, missingDetail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkDetail(t, tc)
		})
	}
}

func checkDetail(t *testing.T, tc detailCase) {
	t.Helper()
	auth := newAuthorizer(append(holdsAll(), "unit:read opentofu:other/x")...)
	delete(auth.holds, tc.deny)
	var records recordingAudit
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	r := newRigGuarded(t, sourceChecks{recordingAuthorizer: auth, fail: tc.fail}, logger, nil,
		guardOptions{records: &records, limiter: writingLimiter()})
	seedFollows(r, "")
	row := r.store.triggers["trg-follows"]
	row.Source = tc.source
	r.store.plant(row)
	var resolutions, names int
	r.inv.probe = func(id string) {
		if id != netID {
			resolutions++
		}
	}
	cfg := rigConfig(r, r.parts)
	inv := r.inv
	inv.probe = func(id string) {
		if id != netID {
			names++
		}
	}
	cfg.Units = inv
	h, err := triggers.NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.h = h
	code, body, hdr := do(t, r, http.MethodGet, tc.path, "")
	if code != tc.status || strings.TrimSpace(body) != tc.body || hdr.Get("Location") != "" {
		t.Errorf("GET = %d %s, want %d %s", code, body, tc.status, tc.body)
	}
	checkSourceReads(t, tc, auth.seen(), resolutions, names)
	if r.store.written() != 0 || r.disp.fires() != 0 {
		t.Error("GET wrote or fired a trigger")
	}
	checkReadAudit(t, records.denied(), tc.deny)
	checkSourceLog(t, logs.String(), tc)
}

// checkSourceLog wants one line for a failed check of the source, without the
// text of the cause, and no line for a refusal or a source that is gone.
func checkSourceLog(t *testing.T, logs string, tc detailCase) {
	t.Helper()
	want := 0
	if tc.fail {
		want = 1
	}
	if strings.Count(logs, "cannot check the read of the source of a trigger") != want ||
		strings.Contains(logs, errDatabaseDown.Error()) {
		t.Errorf("log = %q, want %d lines of a failed check", logs, want)
	}
}

func checkSourceReads(t *testing.T, tc detailCase, seen []string, resolutions, names int) {
	t.Helper()
	checks := slices.DeleteFunc(
		seen,
		func(check string) bool { return check == targetRead || check == "namespace:read acme" },
	)
	if len(checks) != tc.checks || len(checks) > 0 && checks[0] != sourceRead || resolutions != tc.resolutions ||
		names != tc.names {
		t.Errorf("checks %v, resolutions %d, names %d", checks, resolutions, names)
	}
}

func checkReadAudit(t *testing.T, entries []audit.Entry, deny string) {
	t.Helper()
	if deny != targetRead {
		if len(entries) != 0 {
			t.Fatal("unexpected audit entry")
		}
		return
	}
	const reason = "denied by policy on GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers/{trigger_id}"
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Reason != reason ||
		entries[0].ObjectID != netID || entries[0].Object != "opentofu:acme/net" || entries[0].Action != "unit:read" ||
		entries[0].Namespace != "acme" || entries[0].Subject != ada || entries[0].JobID != "" {
		t.Fatal("wrong audit for refusal on the target")
	}
}

func TestSourceDisplayIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*coreinventory.Entry)
	}{
		{"namespace", func(e *coreinventory.Entry) { e.Namespace = "other" }},
		{"ID", func(e *coreinventory.Entry) { e.UnitID = "ws-canary" }},
		{"tool", func(e *coreinventory.Entry) { e.Tool = "opentofu" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := fullRig(t)
			seedFollows(r, "")
			cfg := rigConfig(r, r.parts)
			cfg.Units = liarInventory{
				fakeInventory: r.inv,
				gets:          new(atomic.Int64),
				lie: func(e coreinventory.Entry) coreinventory.Entry {
					if e.UnitID == appID {
						tc.change(&e)
						e.Name = "private-canary"
					}
					return e
				},
			}
			h, err := triggers.NewHandler(cfg)
			if err != nil {
				t.Fatal(err)
			}
			r.h = h
			code, body, _ := do(t, r, http.MethodGet, detailPath, "")
			if code != http.StatusOK || strings.TrimSpace(body) != followsStart+unnamedSource+followsEnd+"}" {
				t.Errorf("wrong source after inventory change: %d %s", code, body)
			}
		})
	}
}

func TestDeliveryFieldsOmitted(t *testing.T) {
	t.Parallel()
	r := fullRig(t)
	seedScheduleSelection(r)
	check := func(method, path, doc string, status int) {
		t.Helper()
		code, body, _ := do(t, r, method, path, doc)
		if code != status || strings.Contains(body, "delivery") {
			t.Errorf("%s %s = %d %s", method, path, code, body)
		}
	}
	check(http.MethodGet, detailPath, "", http.StatusOK)
	r = fullRig(t)
	const doc = `{"kind":"follows","source":{"id":"ws-2"}}`
	check(http.MethodPost, basePath, doc, http.StatusCreated)
	check(http.MethodPut, basePath+"/trg-1", doc, http.StatusOK)
}

// TestSaveOmitsHiddenDelivery takes the read of the source away after the write.
// The answer of a save then has no name of the source and no delivery field.
func TestSaveOmitsHiddenDelivery(t *testing.T) {
	t.Parallel()
	const doc = `{"kind":"follows","source":{"id":"ws-2"}}`
	for method, path := range map[string]string{http.MethodPost: basePath, http.MethodPut: detailPath} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			auth := newAuthorizer(holdsAll()...)
			r := newRig(t, auth)
			if method == http.MethodPut {
				seedFollows(r, "")
			}
			r.store.onPut = func() { delete(auth.holds, sourceRead) }
			code, body, _ := do(t, r, method, path, doc)
			if code/100 != 2 || !strings.Contains(body, unnamedSource) || strings.Contains(body, "delivery") {
				t.Errorf("%s = %d %s, want an unnamed source and no delivery field", method, code, body)
			}
		})
	}
}

// TestSaveWithAFailedSourceCheck wants a server error for a check that failed,
// and no denied entry, because nothing refused the caller.
func TestSaveWithAFailedSourceCheck(t *testing.T) {
	t.Parallel()
	var records recordingAudit
	auth := newAuthorizer(holdsAll()...)
	r := newRigGuarded(t, sourceChecks{recordingAuthorizer: auth, fail: true}, slog.New(slog.DiscardHandler), nil,
		guardOptions{records: &records, limiter: writingLimiter()})
	r.limits.set(sourceFull(), nil)
	code, body, _ := do(t, r, http.MethodPost, basePath, `{"kind":"follows","source":{"id":"ws-2"}}`)
	if code != http.StatusInternalServerError || strings.Contains(body, errDatabaseDown.Error()) {
		t.Errorf("POST = %d %s, want 500 with no cause", code, body)
	}
	if len(records.denied()) != 0 || r.store.written() != 0 {
		t.Error("a failed check wrote a denied entry or a trigger")
	}
	if r.limits.count() != 0 {
		t.Error("the server counted the followers of a source with a failed check")
	}
}
