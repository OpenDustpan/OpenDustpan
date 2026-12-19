package triggers_test

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/triggers"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/trigger"
)

func TestRefuseRunAsBeforeSource(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		for _, id := range []string{"prn-private-canary", "bad/id"} {
			t.Run(method+"/"+id, func(t *testing.T) {
				t.Parallel()
				refuseSelection(t, method, `"`+id+`"`)
			})
		}
	}
}

func refuseSelection(t *testing.T, method, id string) {
	t.Helper()
	var log recordingAudit
	r := newRigGuarded(
		t,
		newAuthorizer(holdsAll()...),
		slog.New(slog.DiscardHandler),
		nil,
		guardOptions{records: &log, limiter: writingLimiter()},
	)
	path := basePath
	pattern := "/api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers"
	if method == http.MethodPut {
		seedFollows(r, "")
		path += "/trg-follows"
		pattern += "/{trigger_id}"
	}
	r.inv.probe = func(u string) {
		if u == appID {
			t.Error("read the source before checking act-as authority")
		}
	}
	h, err := triggers.NewHandler(rigConfig(r, r.parts))
	if err != nil {
		t.Fatal(err)
	}
	r.h = h
	code, body, hdr := do(
		t,
		r,
		method,
		path,
		`{"kind":"follows","source":{"id":"`+appID+`"},"runAsPrincipal":`+id+`}`,
	)
	if code != http.StatusForbidden ||
		body != `{"message":"forbidden","code":403,"errorCode":"access.denied"}`+"\n" ||
		hdr.Get("Location") != "" {
		t.Fatalf("unexpected denial, status %d", code)
	}
	if r.store.written() != 0 || r.disp.fires() != 0 || r.limits.count() != 0 {
		t.Fatal("refusal reached limits, save or fire")
	}
	checkRunAsAudit(t, log.denied(), method, pattern)
}

func checkRunAsAudit(t *testing.T, entries []audit.Entry, method, pattern string) {
	t.Helper()
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].ObjectID != netID ||
		entries[0].Namespace != "acme" ||
		entries[0].Action != string(trigger.SettingsAction) ||
		entries[0].Reason != "trigger.run-as-denied on "+method+" "+pattern ||
		entries[0].JobID != "" {
		t.Fatal("wrong run-as denial")
	}
}

func seedFollows(r *rig, id string) {
	var row trigger.Trigger
	row.ID, row.Unit, row.Kind, row.Source, row.Enabled = "trg-follows", unitNet(), trigger.KindFollows, graphUnit(
		"pulumi",
		appID,
	), true
	row.LastSaver, row.LastSaverID, row.RunAsID = ada, "prn-"+ada, id
	r.store.plant(row)
}

func TestHiddenRunAs(t *testing.T) {
	t.Parallel()
	r := newRig(t, newAuthorizer(holdsAll()...))
	seedFollows(r, "prn-private-canary")
	for _, path := range []string{basePath, basePath + "/trg-follows"} {
		code, body, _ := do(t, r, http.MethodGet, path, "")
		if code != http.StatusOK || strings.Contains(body, "private-canary") ||
			strings.Contains(body, "runAsPrincipal") {
			t.Fatal("disclosed the run-as ID")
		}
	}
}

func TestMalformedRunAs(t *testing.T) {
	t.Parallel()
	for _, value := range []string{`null`, `""`, `{}`, `"prn-one","runAsPrincipal":"prn-two"`} {
		refuseSelection(t, http.MethodPost, value)
	}
}
