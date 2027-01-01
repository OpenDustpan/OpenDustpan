package triggers_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/api/triggers"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/trigger"
)

func TestRefuseRunAsBeforeSource(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		for _, id := range []string{"prn-private-canary", "bad/id"} {
			t.Run(method+"/"+id, func(t *testing.T) {
				t.Parallel()
				for _, kind := range []trigger.Kind{trigger.KindFollows, trigger.KindSchedule} {
					refuseSelection(t, method, `"`+id+`"`, kind)
				}
			})
		}
	}
}

func refuseSelection(t *testing.T, method, id string, kind trigger.Kind) {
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
		if kind == trigger.KindSchedule {
			seedScheduleSelection(r)
		} else {
			seedFollows(r, "")
		}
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
	doc := `{"kind":"follows","source":{"id":"` + appID + `"},"runAsPrincipal":` + id + `}`
	if kind == trigger.KindSchedule {
		doc = strings.TrimSuffix(scheduleDoc, "}") + `,"runAsPrincipal":` + id + `}`
	}
	code, body, hdr := do(
		t,
		r,
		method,
		path,
		doc,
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
	auth := newAuthorizer(holdsAll()...)
	r := newRig(t, auth)
	seedFollows(r, "prn-private-canary")
	for _, path := range []string{basePath, basePath + "/trg-follows"} {
		code, body, _ := do(t, r, http.MethodGet, path, "")
		if code != http.StatusOK || strings.Contains(body, "private-canary") ||
			strings.Contains(body, "runAsPrincipal") {
			t.Fatal("disclosed the run-as ID")
		}
		if len(auth.refused) != 0 {
			t.Errorf("GET %s: refusals = %q, want none for a hidden part", path, auth.refused)
		}
	}
}

func TestMalformedRunAs(t *testing.T) {
	t.Parallel()
	for _, value := range []string{`null`, `""`, `{}`, `"prn-one","runAsPrincipal":"prn-two"`} {
		refuseSelection(t, http.MethodPost, value, trigger.KindFollows)
		refuseSelection(t, http.MethodPost, value, trigger.KindSchedule)
	}
}

const scheduleActor = "prn-private-canary"

func seedScheduleSelection(r *rig) {
	var row trigger.Trigger
	row.ID, row.Unit, row.Kind, row.Frequency.Preset, row.Enabled = "trg-follows", unitNet(), trigger.KindSchedule, "daily", true
	row.LastSaver, row.LastSaverID, row.RunAsID = ada, "prn-"+ada, scheduleActor
	r.store.plant(row)
}

func TestScheduleRunAsVisibility(t *testing.T) {
	t.Parallel()
	for _, path := range []string{basePath, basePath + "/trg-follows"} {
		auth := newAuthorizer(holdsAll()...)
		r := newRig(t, auth)
		seedScheduleSelection(r)
		code, hidden, _ := do(t, r, http.MethodGet, path, "")
		if code != http.StatusOK || strings.Contains(hidden, "private-canary") ||
			strings.Contains(hidden, "runAsPrincipal") {
			t.Fatal("disclosed schedule binding")
		}
		auth.holds[string(identity.ActionPrincipalManageTokens)+" "+identity.PrincipalObject(scheduleActor).String()] = true
		code, visible, _ := do(t, r, http.MethodGet, path, "")
		field := `"runAsPrincipal":"` + scheduleActor + `",`
		if code != http.StatusOK || strings.Count(visible, field) != 1 ||
			strings.Replace(visible, field, "", 1) != hidden {
			t.Fatalf("unexpected selection response: %s", visible)
		}
	}
}

// firstBindAuthorizer allows the first check of the run-as action and refuses
// each later one, as after a revoked grant.
type firstBindAuthorizer struct {
	*recordingAuthorizer

	binds atomic.Int64
}

func (a *firstBindAuthorizer) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	err := a.Probe(ctx, p, action, obj)
	if err != nil {
		a.mu.Lock()
		defer a.mu.Unlock()

		a.refused = append(a.refused, string(action)+" "+obj.String())
	}

	return err
}

func (a *firstBindAuthorizer) Probe(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if action != identity.ActionPrincipalManageTokens {
		return a.recordingAuthorizer.Probe(ctx, p, action, obj)
	}
	if a.binds.Add(1) > 1 {
		return identity.ErrDenied
	}
	return nil
}

// TestFirstBindRefusals checks that only a real denial enters the refusal log.
func TestFirstBindRefusals(t *testing.T) {
	t.Parallel()

	auth := &firstBindAuthorizer{recordingAuthorizer: newAuthorizer(), binds: atomic.Int64{}}
	var caller identity.Principal

	obj := identity.ServerObject()
	if err := auth.Probe(t.Context(), caller, identity.ActionUnitRead, obj); !errors.Is(err, identity.ErrDenied) ||
		len(auth.refused) != 0 {
		t.Fatalf("probe = %v, refusals = %v, want a quiet denial", err, auth.refused)
	}

	if err := auth.Authorize(t.Context(), caller, identity.ActionUnitRead, obj); !errors.Is(err, identity.ErrDenied) ||
		len(auth.refused) != 1 {
		t.Fatalf("authorize = %v, refusals = %v, want one recorded denial", err, auth.refused)
	}
}

// TestRunAsHiddenByHandler proves that the handler checks the action itself:
// the manager already let the ID through.
func TestRunAsHiddenByHandler(t *testing.T) {
	t.Parallel()
	for _, kind := range []trigger.Kind{trigger.KindFollows, trigger.KindSchedule} {
		auth := &firstBindAuthorizer{recordingAuthorizer: newAuthorizer(holdsAll()...), binds: atomic.Int64{}}
		r := newRig(t, auth)
		if kind == trigger.KindSchedule {
			seedScheduleSelection(r)
		} else {
			seedFollows(r, scheduleActor)
		}
		code, body, _ := do(t, r, http.MethodGet, basePath+"/trg-follows", "")
		if code != http.StatusOK || strings.Contains(body, "private-canary") || auth.binds.Load() != 2 {
			t.Fatalf(
				"%s: status %d, %d checks of the action, or the ID is in the answer",
				kind, code, auth.binds.Load(),
			)
		}
		if len(auth.refused) != 0 {
			t.Errorf("%s: refusals = %q, want none for a hidden part", kind, auth.refused)
		}
	}
}
