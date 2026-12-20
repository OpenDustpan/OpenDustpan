//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// supersededGraceKey is the key of the grace period of superseded checkpoint
// blobs.
const supersededGraceKey = "stack.supersededGraceMinutes"

// TestSupersededGraceSetting reads the grace period of superseded checkpoint
// blobs, changes it and checks the refusals, on a server of each store. No
// CLI reads the setting, so the steps call the settings route with the token
// of the administrator, as the docs page does.
func TestSupersededGraceSetting(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)

			supersededGraceScenario(t.Context(), t, env)
		})
	}
}

// supersededGraceScenario runs the steps of the docs page.
func supersededGraceScenario(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	// The refusal of a shorter period below needs freshAuthEnabled on. It
	// goes on before the first read of the revision.
	restoreFreshAuth := env.EnableFreshAuth(ctx, t)
	defer restoreFreshAuth()

	// The first read shows the default of 60 minutes.
	read, doc := settingsRead(ctx, t, env, settingsRoute)

	item := settingFor(t, doc, supersededGraceKey)
	if item.Value != float64(60) || item.Source != "default" || item.Locked || !item.DatabaseLayer ||
		item.Apply != "live" {
		t.Fatalf("%s = %+v, want 60 from the default, unlocked, with a database layer, applied live",
			supersededGraceKey, item)
	}

	tag := read.Header.Get("ETag")

	supersededGraceRefusals(ctx, t, env, tag)

	// A longer period keeps blobs longer and needs no fresh authentication.
	settingsWant(ctx, t, env,
		settingsReq{path: settingsRoute, ifMatch: tag, body: `{"` + supersededGraceKey + `":180}`},
		settingsAnswer{status: http.StatusOK, code: ""})

	read, doc = settingsRead(ctx, t, env, settingsRoute)
	if item = settingFor(t, doc, supersededGraceKey); item.Value != float64(180) || item.Source != "database" {
		t.Fatalf("%s = %+v, want 180 from the database", supersededGraceKey, item)
	}

	tag = read.Header.Get("ETag")

	supersededGraceShorter(ctx, t, env, tag)
}

// supersededGraceRefusals proves that a value outside 60 to 10080 gets 400.
func supersededGraceRefusals(ctx context.Context, t *testing.T, env *e2e.Env, tag string) {
	t.Helper()

	// A value outside 60 to 10080 gets 400 and the default stays.
	for _, value := range []string{`59`, `0`, `10081`, `-60`, `1e2`, `60.0`, `"120"`, `""`} {
		settingsWant(
			ctx,
			t,
			env,
			settingsReq{path: settingsRoute, ifMatch: tag, body: `{"` + supersededGraceKey + `":` + value + `}`},
			settingsAnswer{status: http.StatusBadRequest, code: "settings.value-invalid"},
		)
	}
}

// supersededGraceShorter proves that a shorter period needs a fresh
// authentication, and that a fresh console session sets it.
func supersededGraceShorter(ctx context.Context, t *testing.T, env *e2e.Env, tag string) {
	t.Helper()

	// A shorter period reduces security. An access token never gives the
	// fresh authentication, so the change is refused and 180 stays.
	resp, refused := settingsPatch(ctx, t, env, settingsReq{
		path: settingsRoute, ifMatch: tag, body: `{"` + supersededGraceKey + `":60}`,
	})
	if resp.Status != http.StatusForbidden || refused.ErrorCode != "mfa.fresh-step-required" {
		t.Fatalf("PATCH 60 with an access token answers %d %q (%s), want 403 mfa.fresh-step-required",
			resp.Status, refused.ErrorCode, resp.Body)
	}

	status, body := env.FreshAdminMergePatch(ctx, t, settingsRoute, tag, `{"`+supersededGraceKey+`":60}`)
	if status != http.StatusOK {
		t.Fatalf("PATCH 60 with a fresh console session answers %d %s, want 200", status, body)
	}

	_, doc := settingsRead(ctx, t, env, settingsRoute)
	if item := settingFor(t, doc, supersededGraceKey); item.Value != float64(60) || item.Source != "database" {
		t.Fatalf("%s = %+v, want 60 from the database", supersededGraceKey, item)
	}
}
