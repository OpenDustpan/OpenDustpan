package dustpan

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

func TestStartSnapshotsProfileSteps(t *testing.T) {
	t.Parallel()
	env := artifactWiring(t)
	unit, pool := seedStartSettings(t, &env, "stored")
	ctx, ns := t.Context(), env.ns
	env.cfg.unitSettingsStore = env.store.UnitSettings()
	env.cfg.profiles.store = env.store.Profiles()
	const id = "prf-0000000000000000000000000000000a"
	seedPlanProfile(t, &env, id)

	record, err := env.cfg.unitSettingsStore.Get(ctx, unit)
	if err != nil {
		t.Fatal(err)
	}
	record.Execution = unitsettings.Execution{Source: job.SourceProfile, Profile: id}
	_, err = env.cfg.unitSettingsStore.Put(ctx, &record, record.Version, ns.Fence(),
		nsChange(ns.CreatedAt, ns.Name, "settings"))
	if err != nil {
		t.Fatal(err)
	}

	// The store reserves zero milliseconds for a live profile.
	now := ns.CreatedAt
	env.cfg.now = func() time.Time { return now }
	handler := settingsStartHandler(t, &env, unit, "stored")
	start := func() *httptest.ResponseRecorder {
		const body = `{"unit":{"tool":"opentofu","name":"net"},"operation":"plan"}`
		req := httptest.NewRequestWithContext(ctx, http.MethodPost,
			"/api/dustpan/v1/namespaces/acme/jobs", strings.NewReader(body))
		req.Header.Set("Authorization", "token "+artifactRouteToken)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := start(); rec.Code != http.StatusCreated {
		t.Fatalf("plan status = %d", rec.Code)
	}

	now = now.Add(time.Second)
	anchor := profile.Anchor{Namespace: ns.Name, ID: id, Latest: 1}
	deletion := profile.Deletion{Anchor: anchor, PurgeAfter: now.Add(time.Hour)}
	entries := []audit.Entry{nsChange(now, ns.Name, "profile")}
	if err = env.cfg.profiles.store.Delete(ctx, deletion, ns.Fence(), entries); err != nil {
		t.Fatal(err)
	}
	before := len(scheduleEntries(t, &env))
	if rec := start(); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), `"errorCode":"execution.source-missing"`) {
		t.Fatalf("start after profile removal = %d, want a missing source", rec.Code)
	}
	if got := scheduleEntries(t, &env); len(got) != before+1 || got[0].Outcome != audit.OutcomeDenied {
		t.Error("want one denial after profile removal")
	}
	checkStartRows(t, &env, unit, pool, "stored")
	checkSavedPlanProfile(t, &env, id)
}

func checkSavedPlanProfile(t *testing.T, env *artifactEnv, id string) {
	t.Helper()

	var filter job.Filter
	filter.Namespace = env.ns.Name
	page, err := env.store.Jobs().List(t.Context(), filter)
	if err != nil || len(page.Jobs) != 1 {
		t.Fatal("want only the original plan")
	}
	spec := &page.Jobs[0].Spec
	evidence := spec.Execution()
	origin := evidence.StepsOrigin()
	if origin.Source != job.SourceProfile || origin.ProfileID != id || origin.Revision != 1 || origin.Digest == "" ||
		evidence.TimeoutsOrigin() != origin || evidence.Timeout(job.PhasePlan) != time.Hour {
		t.Error("the saved plan lost its profile or time limit")
	}
	if len(spec.Steps) != 1 || spec.Steps[0].Name != "inspect" ||
		!slices.Equal(spec.Steps[0].Args, []string{"tofu", "plan"}) {
		t.Error("the saved plan lost its commands")
	}
}

func seedPlanProfile(t *testing.T, env *artifactEnv, id profile.ID) {
	t.Helper()
	const doc = "schemaVersion: 1\nvalues: { region: a }\nexecution:\n  commands:\n    plan:\n" +
		"      - { name: inspect, role: tool, phase: plan, args: [tofu, plan] }\n  timeouts: { plan: 1h }\n"
	ns := env.ns
	var p profile.Profile
	p.ID, p.Namespace, p.Name, p.Latest = id, ns.Name, "review", 1
	p.CreatedAt, p.UpdatedAt, p.CreatedBy = ns.CreatedAt, ns.CreatedAt, "alice"
	var r profile.Revision
	r.Profile, r.Number, r.Author, r.CreatedAt = id, 1, p.CreatedBy, p.CreatedAt
	r.Document, r.SHA256 = []byte(doc), fmt.Sprintf("%x", sha256.Sum256([]byte(doc)))
	entries := []audit.Entry{nsChange(ns.CreatedAt, ns.Name, "profile")}
	if _, err := env.cfg.profiles.store.Create(t.Context(), p, r, ns.Fence(), entries); err != nil {
		t.Fatal(err)
	}
}
