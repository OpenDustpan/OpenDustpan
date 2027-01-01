package dustpan

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestJobAfterRestoreTakesTheOldRepository records a known gap: a person gave the
// unit another repository after the backup, and the next job that names no
// location takes the code of the old one after a restore. The change that
// closes the gap turns this case round.
func TestJobAfterRestoreTakesTheOldRepository(t *testing.T) {
	t.Parallel()

	oldCode := plannerLocation("", "acme/project", "main", "net")
	newCode := plannerLocation("", "acme/replacement", "trunk", "net")

	t.Run("with no restore the job takes the new repository", func(t *testing.T) {
		t.Parallel()

		if got := locationOfNextJob(t, newCode, nil); got != newCode {
			t.Errorf("location of the job = %+v, want %+v", got, newCode)
		}
	})

	for _, kind := range storetest.RestoreKinds() {
		t.Run(kind.Name, func(t *testing.T) {
			t.Parallel()

			if got := locationOfNextJob(t, newCode, &kind); got != oldCode {
				t.Errorf(
					"location of the job = %+v, want %+v: when the gap is closed, turn this case round",
					got,
					oldCode,
				)
			}
		})
	}
}

// locationOfNextJob gives the unit of seedStartSettings the code location loc,
// restores the backup from before that change when kind is not nil, and starts a
// plan that names no location through the API. It returns the code location in
// the stored spec of the job.
func locationOfNextJob(t *testing.T, loc job.Location, kind *storetest.RestoreKind) job.Location {
	t.Helper()

	env := artifactWiring(t)
	unit, pool := seedStartSettings(t, &env, "stored")
	env.cfg.unitSettingsStore = env.store.UnitSettings()
	env.cfg.gitHost.store = env.store.GitHost()
	handler := settingsStartHandler(t, &env, unit, "stored")

	change := func() {
		record := unitRecord(pool, loc)
		record.Unit, record.UpdatedAt = unit, env.ns.CreatedAt

		_, err := env.store.UnitSettings().Put(
			t.Context(), record, 1, env.ns.Fence(), nsChange(env.ns.CreatedAt, env.ns.Name, "settings"),
		)
		if err != nil {
			t.Fatalf("change the code location: %v", err)
		}
	}

	if kind == nil {
		change()
	} else {
		storetest.RestoreAfter(t, env.store, *kind, change)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/dustpan/v1/namespaces/acme/jobs",
		strings.NewReader(`{"unit":{"tool":"opentofu","name":"net"},"operation":"plan"}`))
	req.Header.Set("Authorization", "token "+artifactRouteToken)
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("start a job = %d, want 201: %s", rec.Code, rec.Body)
	}

	var filter job.Filter

	filter.Namespace = env.ns.Name

	page, err := env.store.Jobs().List(t.Context(), filter)
	if err != nil || len(page.Jobs) != 1 {
		t.Fatalf("jobs = %d, %v; want one", len(page.Jobs), err)
	}

	return page.Jobs[0].Spec.Location
}
