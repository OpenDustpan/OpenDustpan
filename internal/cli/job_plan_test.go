package cli_test

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	planJob = "job-0123456789abcdefghij"
	// planPath is the route that the command reads.
	planPath = "/api/dustpan/v1/namespaces/acme/jobs/" + planJob + "/plan/summary?pageSize=50"
	// planTop is the part of a page before its counts.
	planTop = `{"planBinding":{"plan":"pln-1","displaySha256":"ab","applySha256":"","stateVersion":"sv-1"},` +
		`"tool":"OpenTofu","revealed":false,`
)

// planPageOf returns one page of a plan with two changes.
func planPageOf(token string, changes ...string) string {
	return planTop + `"counts":{"replace":1,"update":1},"needsAttention":1,"unknownValues":1,` +
		`"notListed":{"outputs":2},"changes":[` + strings.Join(changes, ",") + `],"nextPageToken":"` + token + `"}`
}

const (
	replaceChange = `{"address":"r.a","kind":"replace","replaceOrder":"delete-first","needsAttention":true,` +
		`"values":[{"path":"/id","before":{"state":"value","value":"i-1"},"after":{"state":"unknown"}},` +
		`{"path":"/pw","before":{"state":"masked","reason":"sensitive"},` +
		`"after":{"state":"masked","reason":"not-stored"}}],"valuesOmitted":3}`
	updateChange = `{"address":"r.b","kind":"update","values":[{"path":"","before":{"state":"absent"},` +
		`"after":{"state":"omitted","size":20000}},{"path":"/n","before":{"state":"new-state"},` +
		`"after":{"state":"value","value":{"a":[1,null]}}}]}`
)

const planOutput = `Plan pln-1 of job ` + planJob + ` (OpenTofu)
SHA-256 of the readable plan: ab
Changes: 1 replace, 1 update
Changes that need attention: 1
Values that are unknown until the apply: 1
Values that the plan does not hold, and that can also be unknown: 1
Outputs that change (not listed): 2
Resources with drift (not listed): the plan does not tell

! replace r.a (delete-first)
    /id: "i-1" -> (unknown until the apply)
    /pw: (masked: sensitive) -> (masked: not-stored)
    3 more values are not listed

  update r.b
    (the whole resource): (none) -> (too large to show: 20000 bytes)
    /n: (new-state) -> {"a":[1,null]}
`

func planArgs(url string, more ...string) []string {
	return append([]string{"--server", url, "--namespace", "acme"}, more...)
}

func TestJobPlanReadsEachPage(t *testing.T) {
	setTokenEnv(t, "")

	pages := []commandAnswer{
		{"GET", planPath, "", 200, planPageOf("next&page", replaceChange)},
		{"GET", planPath + "&pageToken=next%26page", "", 200, planPageOf("", updateChange)},
	}

	got := runCommand(t, "job plan", planArgs(serveCollectionCommands(t, pages).URL, planJob), "variable")
	checkCollectionResult(t, got, planOutput, "")

	got = runCommand(t, "job plan",
		planArgs(serveCollectionCommands(t, pages).URL, "--output", "json", planJob), "variable")

	var doc struct {
		Changes       []json.RawMessage `json:"changes"`
		Counts        map[string]int    `json:"counts"`
		NextPageToken *string           `json:"nextPageToken"`
	}

	if err := json.Unmarshal([]byte(got.Output), &doc); err != nil || got.Error != "" {
		t.Fatalf("output %q, error %q: %v", got.Output, got.Error, err)
	}

	if len(doc.Changes) != 2 || doc.Counts["replace"] != 1 || doc.NextPageToken != nil {
		t.Errorf("document = %+v, want both changes and no page token", doc)
	}
}

// TestJobPlanPrintsNoPartOfAPlan proves that the command prints nothing when
// it does not have the whole plan.
func TestJobPlanPrintsNoPartOfAPlan(t *testing.T) {
	first := commandAnswer{"GET", planPath, "", 200, planPageOf("p2", replaceChange)}
	second := func(answer string) []commandAnswer {
		return []commandAnswer{first, {"GET", planPath + "&pageToken=p2", "", 200, answer}}
	}

	for name, tc := range map[string]struct {
		answers []commandAnswer
		want    string
	}{
		"another plan on the next page": {
			second(strings.Replace(planPageOf("", updateChange), "pln-1", "pln-2", 1)), "does not hold the whole plan",
		},
		"another hash on the next page": {
			second(strings.Replace(planPageOf("", updateChange), `"ab"`, `"cd"`, 1)), "does not hold the whole plan",
		},
		"an empty next page": {second(planPageOf("p2")), "does not hold the whole plan"},
		"too many changes":   {second(planPageOf("p2", updateChange, updateChange)), "does not hold the whole plan"},
		"a missing change": {
			[]commandAnswer{{"GET", planPath, "", 200, planPageOf("", replaceChange)}}, "does not hold the whole plan",
		},
		"another document": {[]commandAnswer{{"GET", planPath, "", 200, `{"ok":true}`}}, "does not hold the whole plan"},
		"no plan ID": {
			[]commandAnswer{{"GET", planPath, "", 200, `{"counts":{},"changes":[]}`}}, "does not hold the whole plan",
		},
		"no changes field": {
			[]commandAnswer{{"GET", planPath, "", 200, planTop + `"counts":{}}`}}, "does not hold the whole plan",
		},
		"no plan": {
			[]commandAnswer{{
				"GET", planPath, "", 404, `{"message":"the job has no complete plan","errorCode":"job.plan-not-available"}`,
			}}, "the job has no complete plan",
		},
		"an error on the next page": {
			[]commandAnswer{first, {
				"GET", planPath + "&pageToken=p2", "", 410, `{"message":"redacted","errorCode":"job.plan-redacted"}`,
			}}, "redacted",
		},
	} {
		t.Run(name, func(t *testing.T) {
			setTokenEnv(t, "")

			srv := serveCollectionCommands(t, tc.answers)
			checkCollectionResult(t, runCommand(t, "job plan", planArgs(srv.URL, planJob), "variable"), "", tc.want)
		})
	}
}

// TestJobPlanShowsHiddenCharacters sends the characters that change what a
// terminal shows, in each text of a plan. Go text holds them as escapes.
func TestJobPlanShowsHiddenCharacters(t *testing.T) {
	const hidden = "\\u001b]0;x\\u0007\\u202e\\n\\udb40\\udc41"

	page := planTop + `"counts":{"unknown":1},"notListed":{},"changes":[{"address":"r` + hidden + `","kind":"unknown` +
		hidden + `","toolAction":"t` + hidden + `","movedFrom":"m` + hidden + `","deposed":"d` + hidden +
		`","replaceOrder":"o` + hidden + `","values":[{"path":"/p` + hidden + `","before":{"state":"s` + hidden +
		`"},"after":{"state":"masked","reason":"r` + hidden + `"}},{"path":"/v","before":{"state":"absent"},` +
		`"after":{"state":"value","value":"` + "\u202e\U000E0041" + `"}}]}]}`
	page = strings.Replace(page, `"tool":"OpenTofu"`, `"tool":"o`+hidden+`"`, 1)

	for _, output := range []string{"", "json"} {
		t.Run("output "+output, func(t *testing.T) {
			setTokenEnv(t, "")

			srv := serveCollectionCommands(t, []commandAnswer{{"GET", planPath, "", 200, page}})
			got := runCommand(t, "job plan", planArgs(srv.URL, "--output", output, planJob), "variable")

			if got.Error != "" || !strings.Contains(got.Output, `\u001b]0;x\u0007\u202e`) ||
				!strings.Contains(got.Output, `\udb40\udc41`) {
				t.Errorf("output = %q, error = %q, want the escapes", got.Output, got.Error)
			}

			if strings.ContainsAny(got.Output, "\x1b\x07\u202e\U000E0041") {
				t.Errorf("output %q holds a hidden character", got.Output)
			}
		})
	}
}

func TestJobPlanRefusesBadArguments(t *testing.T) {
	for name, args := range map[string][]string{
		"no job":          {"--namespace", "acme"},
		"two jobs":        {"--namespace", "acme", planJob, planJob},
		"a path as a job": {"--namespace", "acme", "../runner-pools"},
		"a query":         {"--namespace", "acme", planJob + "?x=1"},
		"a long job":      {"--namespace", "acme", strings.Repeat("a", 65)},
		"no namespace":    {planJob},
		"a bad namespace": {"--namespace", "../x", planJob},
		"another output":  {"--namespace", "acme", "--output", "yaml", planJob},
	} {
		t.Run(name, func(t *testing.T) {
			setTokenEnv(t, "")

			// The server fails the test on each request.
			srv := serveCollectionCommands(t, nil)
			got := runCommand(t, "job plan", append([]string{"--server", srv.URL}, args...), "variable")
			checkCollectionResult(t, got, "", "run opendustpan job plan")
		})
	}
}
