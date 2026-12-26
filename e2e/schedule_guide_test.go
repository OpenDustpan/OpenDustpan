//go:build e2e

package e2e_test

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

func TestScheduleGuide(t *testing.T) {
	t.Parallel()

	commands, err := e2e.CollectCommands(repoRoot(t), []string{"docs/guides/schedule-triggers.md"})
	if err != nil {
		t.Fatal(err)
	}
	if len(commands) != 4 {
		t.Fatalf("got %d schedule commands, want 4", len(commands))
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
			guide := operatorGuide{
				server: env, dir: t.TempDir(), commands: commands,
				ids: map[string]string{"unit_id": makeNotifyWorkspace(t, env, "web")},
			}
			runScheduleGuide(t, guide, triggerGuidePerson(t, guide))
		})
	}
}

const (
	dailyRule          = `{"kind":"schedule","frequency":{"preset":"daily"}}`
	weekdayRule        = `{"kind":"schedule","frequency":{"cron":"30 4 * * 1-5"},"enabled":false}`
	jobsPoolRule       = `{"name":"jobs","purpose":"jobs"}`
	scheduleRoute      = "/units/$unit_id/triggers"
	savedScheduleRoute = scheduleRoute + "/$trigger_id"
)

type scheduleCommand struct {
	route  string
	method string
}

// Match the whole block before substituting fixture IDs or varying the body.
func scheduleWriteCommand(t *testing.T, g operatorGuide, index int) scheduleCommand {
	t.Helper()

	var route, method, example string
	switch index {
	case 0:
		route, example = scheduleRoute, dailyRule
	case 2:
		route, example, method = savedScheduleRoute, weekdayRule, "-X PUT "
	case 3:
		route, example = "/runner-pools", jobsPoolRule
	default:
		t.Fatalf("unsupported schedule write index %d", index)
	}
	const prefix = "curl -q -sS --fail-with-body -H @access.header "
	want := prefix + method + "-d '" + example + `' "$api` + route + `"`
	if strings.TrimSpace(g.commands[index].Text()) != want {
		t.Fatalf("schedule block %d differs from the tested command", index+1)
	}
	return scheduleCommand{route: route, method: method}
}

// Only fixed options and the local server reach curl. Never execute page text.
func scheduleWrite(t *testing.T, g operatorGuide, index int, body string, status int) []byte {
	t.Helper()

	write := scheduleWriteCommand(t, g, index)
	route := write.route
	for key, id := range g.ids {
		route = strings.ReplaceAll(route, "$"+key, id)
	}
	cmd := exec.CommandContext(t.Context(), "curl", "-q", "-sS", "--fail-with-body", "-H", "@access.header")
	cmd.Args = append(cmd.Args, strings.Fields(write.method)...)
	cmd.Args = append(cmd.Args, "-d", body, "-w", "\n%{http_code}", g.server.URL+operatorBase+route)
	cmd.Dir = g.dir
	cmd.Env = []string{"CURL_CA_BUNDLE=" + g.server.CABundle()}
	out, err := cmd.Output()
	if status >= http.StatusBadRequest {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 22 {
			t.Fatal("expected curl to report an HTTP error")
		}
	} else if err != nil {
		t.Fatal(err)
	}
	suffix := "\n" + strconv.Itoa(status)
	if out == nil || !strings.HasSuffix(string(out), suffix) {
		t.Fatalf("expected HTTP %d", status)
	}
	return out[:len(out)-len(suffix)]
}

func runScheduleGuide(t *testing.T, g operatorGuide, saver string) {
	t.Helper()

	var refusal struct {
		Code string            `json:"errorCode"`
		Args map[string]string `json:"errorArgs"`
	}
	data := scheduleWrite(t, g, 0, dailyRule, http.StatusConflict)
	if json.Unmarshal(data, &refusal) != nil || refusal.Code != "runner.pool-required" ||
		!maps.Equal(refusal.Args, map[string]string{"feature": "schedule-triggers", "purpose": "jobs"}) {
		t.Fatal("missing jobs pool diagnosis")
	}
	scheduleWrite(t, g, 3, jobsPoolRule, http.StatusCreated)

	for _, expr := range []string{"0 0 30 2 *", "*/30 * * * *"} {
		var invalid triggerErrDoc
		body := `{"kind":"schedule","frequency":{"cron":"` + expr + `"}}`
		data = scheduleWrite(t, g, 0, body, http.StatusBadRequest)
		if json.Unmarshal(data, &invalid) != nil || invalid.ErrorCode != "trigger.invalid" {
			t.Fatal("missing frequency diagnosis")
		}
	}

	checkScheduleSave(t, g, saver)
}

func checkScheduleSave(t *testing.T, g operatorGuide, saver string) {
	t.Helper()

	var saved triggerDoc
	data := scheduleWrite(t, g, 0, dailyRule, http.StatusCreated)
	if json.Unmarshal(data, &saved) != nil || saved.ID == "" || saved.LastSaver != saver ||
		saved.Unit.ID != g.ids["unit_id"] || !saved.Enabled || saved.Frequency == nil || saved.Frequency.Preset != "daily" {
		t.Fatal("expected the person's daily schedule")
	}
	g.ids["trigger_id"] = saved.ID
	checkScheduleChanges(t, g)
}

func checkScheduleChanges(t *testing.T, g operatorGuide) {
	t.Helper()

	daily := readSchedule(t, g)
	if !*daily.Enabled || len(strings.Fields(daily.Frequency.Expression)) != 5 {
		t.Fatal("expected the enabled daily schedule and its expression")
	}
	scheduleWrite(t, g, 2, weekdayRule, http.StatusOK)
	if off := readSchedule(t, g); *off.Enabled || off.Frequency.Expression != "30 4 * * 1-5" {
		t.Fatal("expected the disabled weekday schedule")
	}
	invalid := strings.Replace(weekdayRule, "30 4 * * 1-5", "*/30 * * * *", 1)
	var refusal triggerErrDoc
	data := scheduleWrite(t, g, 2, invalid, http.StatusBadRequest)
	if json.Unmarshal(data, &refusal) != nil || refusal.ErrorCode != "trigger.invalid" {
		t.Fatal("expected the replacement to fail")
	}
	if unchanged := readSchedule(t, g); *unchanged.Enabled || unchanged.Frequency.Expression != "30 4 * * 1-5" {
		t.Fatal("a refused replacement changed the schedule")
	}
	scheduleWrite(t, g, 2, strings.Replace(weekdayRule, "false", "true", 1), http.StatusOK)
	if on := readSchedule(t, g); !*on.Enabled || on.Frequency.Expression != "30 4 * * 1-5" {
		t.Fatal("expected the enabled weekday schedule")
	}
}

type scheduleReadFrequency struct {
	Expression string `json:"expression"`
}

type scheduleRead struct {
	ID        string                `json:"id"`
	Enabled   *bool                 `json:"enabled"`
	Frequency scheduleReadFrequency `json:"frequency"`
}

func readSchedule(t *testing.T, g operatorGuide) scheduleRead {
	t.Helper()

	var read scheduleRead
	if json.Unmarshal(g.call(t, 1, savedScheduleRoute), &read) != nil ||
		read.ID != g.ids["trigger_id"] || read.Enabled == nil {
		t.Fatal("expected the saved schedule and its enabled state")
	}
	return read
}
