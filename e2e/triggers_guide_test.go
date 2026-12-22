//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

func TestTriggersGuide(t *testing.T) {
	t.Parallel()

	commands, err := e2e.CollectCommands(repoRoot(t), []string{"docs/guides/run-triggers.md"})
	if err != nil {
		t.Fatal(err)
	}
	if len(commands) != 4 {
		t.Fatalf("got %d trigger commands, want 4", len(commands))
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
			unitID := makeNotifyWorkspace(t, env, "web")
			createClockPool(t.Context(), t, env)

			guide := operatorGuide{
				server: env, dir: t.TempDir(), commands: commands,
				ids: map[string]string{"unit_id": unitID},
			}
			saver := triggerGuidePerson(t, guide)
			runTriggerCommands(t, guide, saver)
		})
	}
}

func triggerGuidePerson(t *testing.T, guide operatorGuide) string {
	t.Helper()

	person := newTriggerPerson(t.Context(), t, guide.server, "ann", "")
	principalCall(t.Context(), t, guide.server, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/grants",
		`{"subject":"principal:` + person.principal.ID + `","role":"admin"}`, http.StatusCreated,
	}, &person.grant)

	header := []byte("Authorization: Bearer " + person.token.Secret + "\n")
	if err := os.WriteFile(filepath.Join(guide.dir, "access.header"), header, 0o600); err != nil {
		t.Fatal(err)
	}

	return e2e.SignInSubject("ann@example.com")
}

func runTriggerCommands(t *testing.T, guide operatorGuide, saver string) {
	t.Helper()

	const route = "/units/$unit_id/triggers"
	const schedule = `'{"kind":"schedule","frequency":{"preset":"daily"}}'`

	var saved triggerDoc
	if err := json.Unmarshal(guide.call(t, 0, route, "-d", schedule), &saved); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(saved.ID, "trg-") || saved.Unit.ID != guide.ids["unit_id"] ||
		saved.LastSaver != saver || saved.Kind != "schedule" || saved.Frequency == nil || saved.Frequency.Preset != "daily" {
		t.Fatal("expected a daily schedule on the workspace saved by the signed-in person")
	}

	checkTriggerList(t, guide, route, saved.ID)

	guide.ids["trigger_id"] = saved.ID
	const fire = `'{"reason":"test run","location":{"repository":"acme/infra","ref":"main","directory":"net"}}'`

	var result fireDoc
	if err := json.Unmarshal(guide.call(t, 2, route+"/$trigger_id/fire", "-d", fire), &result); err != nil {
		t.Fatal(err)
	}
	if result.Job.ID == "" {
		t.Fatal("fire returned no job ID")
	}

	guide.ids["job_id"] = result.Job.ID
	job := guide.call(t, 3, "/jobs/$job_id")
	check := inDoc(`"source":"api"`, `"operation":"plan"`, `"trigger":{"id":"`+saved.ID+`","saver":"`+saver+`"}`)
	if err := check(string(job)); err != nil {
		t.Fatal(err)
	}
}

func checkTriggerList(t *testing.T, guide operatorGuide, route, id string) {
	t.Helper()

	var list struct {
		Triggers []triggerDoc `json:"triggers"`
	}
	if err := json.Unmarshal(guide.call(t, 1, route), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Triggers) != 1 || list.Triggers[0].ID != id || !list.Triggers[0].Enabled {
		t.Fatal("expected the saved trigger to be listed and enabled")
	}
}
