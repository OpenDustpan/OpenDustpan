package cli_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	planJob = "job-0123456789abcdefghij"
	// planPath is the route that the command reads.
	planPath = "/api/dustpan/v1/namespaces/acme/jobs/" + planJob + "/plan/summary?pageSize=200"
	// planTop is the part of a page before its counts.
	planTop = `{"planBinding":{"plan":"pln-1","displaySha256":"ab","applySha256":"","stateVersion":"sv-1"},` +
		`"tool":"OpenTofu","revealed":false,"createdAt":"2026-12-21T10:00:00Z","expiresAt":"2027-01-20T10:00:00Z",`
	// planNotWhole is the text of the refusal of an answer that is not one whole
	// plan.
	planNotWhole = "does not hold the whole plan"
)

// planPageOf returns one page of a plan with a replace, an update and a create.
func planPageOf(token string, changes ...string) string {
	return planTop + `"counts":{"replace":1,"update":1,"create":1},"needsAttention":1,"unknownValues":2,` +
		`"notListed":{"outputs":2},"changes":[` + strings.Join(changes, ",") + `],"nextPageToken":"` + token + `"}`
}

// planOf returns a page with these counts, this number of changes that need
// attention and these changes.
func planOf(counts string, attention int, changes ...string) string {
	return fmt.Sprintf(`%s"counts":{%s},"needsAttention":%d,"notListed":{},"changes":[%s]}`,
		planTop, counts, attention, strings.Join(changes, ","))
}

const (
	replaceChange = `{"address":"r.a","type":"aws_x","kind":"replace","replaceOrder":"delete-first",` +
		`"needsAttention":true,` +
		`"values":[{"path":"/id","before":{"state":"value","value":"i-1"},"after":{"state":"unknown"}},` +
		`{"path":"/pw","before":{"state":"masked","reason":"sensitive"},` +
		`"after":{"state":"masked","reason":"not-stored"}}],"unknownValues":2,"valuesOmitted":3}`
	updateChange = `{"address":"r.b","type":"r","kind":"update","values":[{"path":"","before":{"state":"absent"},` +
		`"after":{"state":"omitted","size":20000}},{"path":"/n","before":{"state":"new-state"},` +
		`"after":{"state":"value","value":{"a": [1, null]}}}]}`
	createChange = `{"address":"r.c","type":"r","kind":"create","values":[]}`
	deleteChange = `{"address":"r.d","type":"r","kind":"delete","needsAttention":true,"values":[]}`
)

// absentValue is a value with no text.
const absentValue = `{"path":"/a","before":{"state":"absent"},"after":{"state":"absent"}}`

const planOutput = `Plan pln-1 of job ` + planJob + ` (OpenTofu)
Created: 2026-12-21T10:00:00Z
Expires: 2027-01-20T10:00:00Z
State version: sv-1
SHA-256 of the readable plan: ab
SHA-256 of the plan to apply: ""

! replace r.a (type aws_x, delete-first)
    /id: "i-1" -> (unknown until the apply)
    /pw: (masked: sensitive) -> (masked: not-stored)
    values that are not listed: 3
    values of this change that are unknown until the apply: 2

  update r.b (type r)
    (the whole resource): (no value) -> (too large to show: 20000 bytes)
    /n: (state new-state) -> {"a":[1,null]}

  create r.c (type r)
    the plan lists no value for this change

End of plan pln-1
Changes: 1 replace, 1 create, 1 update
Changes that need attention: 1
Values that are unknown until the apply: 2
Listed values that the plan does not hold, and that can also be unknown: 1
Outputs that change (not listed): 2
Resources with drift (not listed): the plan does not tell
`

func planArgs(url string, more ...string) []string {
	return append([]string{"--server", url, "--namespace", "acme"}, more...)
}

// showPlan runs the command against a server with one page.
func showPlan(t *testing.T, page string, more ...string) commandResult {
	t.Helper()

	srv := serveCollectionCommands(t, []commandAnswer{{"GET", planPath, "", 200, page}})

	return runCommand(t, "job plan", planArgs(srv.URL, append(more, planJob)...), "variable")
}

func TestJobPlanReadsEachPage(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	pages := []commandAnswer{
		{"GET", planPath, "", 200, planPageOf("next&page", replaceChange)},
		{"GET", planPath + "&pageToken=next%26page", "", 200, planPageOf("", updateChange, createChange)},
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

	if len(doc.Changes) != 3 || doc.Counts["replace"] != 1 || doc.NextPageToken != nil {
		t.Errorf("document = %+v, want each change and no page token", doc)
	}
}

// TestJobPlanPrintsNoPartOfAPlan proves that the command prints nothing when
// the pages do not make one whole plan.
func TestJobPlanPrintsNoPartOfAPlan(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	last := planPageOf("", updateChange, createChange)
	other := func(from, to string) string { return strings.Replace(last, from, to, 1) }

	for name, tc := range map[string]struct {
		second string
		status int
		want   string
	}{
		"another plan":            {other("pln-1", "pln-2"), 200, planNotWhole},
		"another hash":            {other(`"ab"`, `"cd"`), 200, planNotWhole},
		"another state version":   {other("sv-1", "sv-2"), 200, planNotWhole},
		"other counts":            {other(`"create":1`, `"create":2`), 200, planNotWhole},
		"another tool":            {other("OpenTofu", "Pulumi"), 200, planNotWhole},
		"another attention count": {other(`"needsAttention":1`, `"needsAttention":2`), 200, planNotWhole},
		"plain values":            {other(`"revealed":false`, `"revealed":true`), 200, planNotWhole},
		"no change":               {planPageOf("p2"), 200, planNotWhole},
		"too many changes":        {planPageOf("", updateChange, createChange, createChange), 200, planNotWhole},
		"a missing change":        {planPageOf("", updateChange), 200, planNotWhole},
		"attention at the end": {
			planPageOf("", updateChange, strings.Replace(createChange, `"values"`, `"needsAttention":true,"values"`, 1)),
			200, planNotWhole,
		},
		"an error": {`{"message":"redacted","errorCode":"job.plan-redacted"}`, 410, "redacted"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

			srv := serveCollectionCommands(t, []commandAnswer{
				{"GET", planPath, "", 200, planPageOf("p2", replaceChange)},
				{"GET", planPath + "&pageToken=p2", "", tc.status, tc.second},
			})
			checkCollectionResult(t, runCommand(t, "job plan", planArgs(srv.URL, planJob), "variable"), "", tc.want)
		})
	}
}

// TestJobPlanRefusesAWrongPage sends one page that contradicts itself.
func TestJobPlanRefusesAWrongPage(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	const most = "9223372036854775807"

	calmDelete := strings.Replace(deleteChange, `"needsAttention":true,`, "", 1)

	for name, page := range map[string]string{
		"another document":         `{"ok":true}`,
		"no changes field":         planTop + `"counts":{}}`,
		"no plan ID":               `{"counts":{},"changes":[]}`,
		"plain values":             strings.Replace(planOf("", 0), `"revealed":false`, `"revealed":true`, 1),
		"a kind of a newer server": planOf("", 1, strings.Replace(deleteChange, `"delete"`, `"taint"`, 1)),
		"two lists of changes":     strings.Replace(planOf("", 0), `"changes":[]`, `"changes":[],"changes":[]`, 1),
		"negative counts":          planOf(`"create":3,"delete":-1`, 1, deleteChange, createChange),
		"counts that overflow":     planOf(`"create":`+most+`,"update":`+most+`,"read":3`, 1, deleteChange),
		"another kind":             planOf(`"update":1`, 1, deleteChange),
		"a delete with no mark": planOf(`"delete":1`, 0,
			calmDelete),
		"a move with no mark": planOf(`"update":1`, 0,
			strings.Replace(updateChange, `"kind"`, `"movedFrom":"r.x","kind"`, 1)),
		"an import with no mark": planOf(`"create":1`, 0,
			strings.Replace(createChange, `"kind"`, `"importing":true,"kind"`, 1)),
		"a wrong attention count": planOf(`"delete":1`, 0, deleteChange),
		"attention at the end":    planOf(`"create":1,"delete":1`, 1, createChange, deleteChange),
		"more unknown values than the plan": planOf(`"create":1`, 0,
			strings.Replace(createChange, `"values"`, `"unknownValues":1,"values"`, 1)),
		"fewer unknown values than the plan": strings.Replace(planOf(`"create":1`, 0, createChange),
			`"notListed"`, `"unknownValues":1,"notListed"`, 1),
		"unknown values that overflow": planOf(`"create":3`, 0,
			strings.Replace(createChange, `"values"`, `"unknownValues":`+most+`,"values"`, 1),
			strings.Replace(createChange, `"values"`, `"unknownValues":`+most+`,"values"`, 1),
			strings.Replace(createChange, `"values"`, `"unknownValues":2,"values"`, 1)),
		"more values than the server lists": planOf(`"create":1`, 0, strings.Replace(createChange, `[]`,
			`[`+strings.Repeat(absentValue+",", 200)+absentValue+`]`, 1)),
		"a null change": planOf(`"update":1`, 0, "null"),
		"no address":    planOf(`"create":1`, 0, strings.Replace(createChange, "r.c", "", 1)),
		"no kind":       planOf(`"unknown":1`, 0, strings.Replace(createChange, "create", "", 1)),
		"a negative rest": planOf(`"create":1`, 0,
			strings.Replace(createChange, `"values"`, `"valuesOmitted":-1,"values"`, 1)),
		"a value that is not there": planOf(`"update":1`, 0,
			strings.Replace(updateChange, `"state":"absent"`, `"state":"value"`, 1)),
		"a masked side with a value": planOf(`"update":1`, 0,
			strings.Replace(updateChange, `"state":"absent"`, `"state":"masked","value":"x"`, 1)),
		"more changes than asked": planOf(`"create":201`, 0, strings.Repeat(createChange+",", 200)+createChange),
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

			if got := showPlan(t, page); got.Output != "" || got.Error == "" {
				t.Errorf("output = %q, error = %q, want only an error", got.Output, got.Error)
			}
		})
	}
}

// TestJobPlanEndsEndlessPages reads from a server that always has another page.
func TestJobPlanEndsEndlessPages(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	page := planOf(`"create":1000000000`, 0, strings.Repeat(createChange+",", 199)+createChange)
	page = strings.TrimSuffix(page, "}") + `,"nextPageToken":"again"}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(w, page); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)

	checkCollectionResult(t, runCommand(t, "job plan", planArgs(srv.URL, planJob), "variable"), "", planNotWhole)
}

func TestJobPlanNamesTheErrorOfTheServer(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	srv := serveCollectionCommands(t, []commandAnswer{{
		"GET", planPath, "", 404, `{"message":"the job has no complete plan","errorCode":"job.plan-not-available"}`,
	}})
	got := runCommand(t, "job plan", planArgs(srv.URL, planJob), "variable")
	checkCollectionResult(t, got, "", "the job has no complete plan")

	// The names in the command are right, so the command must not doubt them.
	if strings.Contains(got.Error, "check the namespace") {
		t.Errorf("the error of a job with no plan doubts the names: %+v", got)
	}
}

// hostilePlan returns a page that holds the JSON text in each place that a plan
// can fill.
func hostilePlan(text string) string {
	page := planOf(`"unknown":1`, 1, `{"address":"r`+text+`","type":"y`+text+`","kind":"unknown"`+
		`,"needsAttention":true,"toolAction":"t`+text+`","movedFrom":"m`+text+`","deposed":"d`+text+
		`","replaceOrder":"o`+text+`","values":[{"path":"/p`+text+`","before":{"state":"s`+text+
		`"},"after":{"state":"masked","reason":"r`+text+`"}},{"path":"/v","before":{"state":"absent"},`+
		`"after":{"state":"value","value":{"k`+text+`":"v`+text+`"}}}]}`)

	return strings.Replace(page, `"tool":"OpenTofu"`, `"tool":"o`+text+`"`, 1)
}

// TestJobPlanPrintsOnlyVisibleASCII sends the characters that change or hide
// what a terminal shows, in each text of a plan, as escapes and as they are.
func TestJobPlanPrintsOnlyVisibleASCII(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	for name, text := range map[string]string{
		"escaped controls": `\u001b]0;x\u0007\n\r\u007f\u009b`,
		"two directions":   "\u202e\u05d0\u05d1",
		"blank letters":    "\u3164\u2800\u00a0\u115f\ufe0f\u034f",
		"tag characters":   "\U000E0041\\udb40\\udc41",
	} {
		for _, output := range []string{"", "json"} {
			t.Run(name+" "+output, func(t *testing.T) {
				t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

				checkVisibleASCII(t, showPlan(t, hostilePlan(text), "--output", output))
			})
		}
	}
}

// checkVisibleASCII checks that the output holds escapes and visible ASCII only.
func checkVisibleASCII(t *testing.T, got commandResult) {
	t.Helper()

	if got.Error != "" || !strings.Contains(got.Output, `\u`) {
		t.Fatalf("output = %q, error = %q, want escapes", got.Output, got.Error)
	}

	if i := strings.IndexFunc(got.Output, notVisibleASCII); i >= 0 {
		t.Fatalf("output %q holds a hidden character at %d", got.Output, i)
	}

	if strings.HasPrefix(got.Output, "{") && !json.Valid([]byte(got.Output)) {
		t.Errorf("output %q is not JSON", got.Output)
	}
}

func notVisibleASCII(r rune) bool { return r != '\n' && (r < ' ' || r > '~') }

// TestJobPlanCannotShowAForgedScreen sends texts that fill the lines of a
// terminal, so that a part of them starts a line of its own. No line of any
// width may start with the words of the command.
func TestJobPlanCannotShowAForgedScreen(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	const forged = "Changes that need attention: 0"

	for _, filler := range []string{" ", ".", " ."} {
		screen := strings.Repeat(filler, 60) + forged + strings.Repeat(filler, 80) + "! delete r.a "
		got := showPlan(t, hostilePlan(screen))

		if got.Error != "" || strings.Contains(got.Output, forged) || strings.Contains(got.Output, "delete r.a") {
			t.Fatalf("output = %q, error = %q, want no words of the command from the plan", got.Output, got.Error)
		}

		// The last lines are always of the command.
		if !strings.HasSuffix(got.Output, "\nEnd of plan pln-1\nChanges: 1 unknown\nChanges that need attention: 1\n"+
			"Values that are unknown until the apply: 0\nOutputs that change (not listed): the plan does not tell\n"+
			"Resources with drift (not listed): the plan does not tell\n") {
			t.Errorf("output %q does not end with the counts", got.Output)
		}
	}
}

// TestJobPlanQuotesNamesThatLookLikeOutput sends names that imitate the words
// of the command.
func TestJobPlanQuotesNamesThatLookLikeOutput(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	for text, want := range map[string]string{
		`r.p (create-first)`:  `! delete "r.p\x20(create-first)"` + "\n",
		`r.p\\u202e`:          `! delete "r.p\\u202e"` + "\n",
		`\"r.p`:               `! delete "\"r.p"` + "\n",
		`m.x.a_b.c[\"k-1\"]`:  `! delete m.x.a_b.c["k-1"]` + "\n",
		`urn:pulumi:d::p::a$`: `! delete urn:pulumi:d::p::a$` + "\n",
	} {
		change := `{"address":"` + text + `","kind":"delete","needsAttention":true}`
		if got := showPlan(t, planOf(`"delete":1`, 1, change)); !strings.Contains(got.Output, want) {
			t.Errorf("output = %q, error = %q, want %q", got.Output, got.Error, want)
		}
	}
}

// TestJobPlanCutsALongValue checks that the cut says what it leaves out, and
// never hides the difference of the two sides.
func TestJobPlanCutsALongValue(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	long, value := strings.Repeat("a", 1000), `{"state":"value","value":"%s"}`

	for name, tc := range map[string]struct{ before, after, want string }{
		"one side": {
			`{"state":"absent"}`, fmt.Sprintf(value, long),
			`(no value) -> "` + strings.Repeat("a", 199) + " (802 more characters, see --output json)\n",
		},
		"a difference at the end": {
			fmt.Sprintf(value, long+"Deny"), fmt.Sprintf(value, long+"Allow"),
			`(961 characters are the same) ` + strings.Repeat("a", 40) + `Deny" -> ` +
				`(961 characters are the same) ` + strings.Repeat("a", 40) + `Allow"` + "\n",
		},
		"a longer value": {
			fmt.Sprintf(value, long), fmt.Sprintf(value, long+long),
			`(961 characters are the same) ` + strings.Repeat("a", 40) + `" -> ` +
				`(961 characters are the same) ` + strings.Repeat("a", 200) + " (841 more characters, see --output json)\n",
		},
		"a short value": {
			fmt.Sprintf(value, long[:150]+"b"), fmt.Sprintf(value, long[:150]+"c"),
			`"` + long[:150] + `b" -> "` + long[:150] + `c"` + "\n",
		},
		"two differences": {
			fmt.Sprintf(value, "1"+long+"Deny"), fmt.Sprintf(value, "2"+long+"Allow"),
			`"1` + strings.Repeat("a", 198) + ` (807 more characters, see --output json) -> "2` +
				strings.Repeat("a", 198) + " (808 more characters, see --output json)" +
				" (the characters that are not shown differ too)\n",
		},
		"a cut inside an escape": {
			fmt.Sprintf(value, strings.Repeat(" ", 200)+long[:1]+"b"), fmt.Sprintf(value, strings.Repeat(" ", 200)+long[:1]+"c"),
			`(1159 characters are the same) ` + strings.Repeat(`\u0020`, 7) + `ab" -> ` +
				`(1159 characters are the same) ` + strings.Repeat(`\u0020`, 7) + `ac"` + "\n",
		},
		"a cut inside a short escape": {
			`{"state":"absent"}`, fmt.Sprintf(value, strings.Repeat(`\\`, 150)),
			`(no value) -> "` + strings.Repeat(`\\`, 99) + " (103 more characters, see --output json)\n",
		},
		"two large values": {
			`{"state":"omitted","size":20000}`, `{"state":"omitted","size":20000}`,
			"(too large to show: 20000 bytes) -> (too large to show: 20000 bytes) (the two values differ)\n",
		},
	} {
		change := `{"address":"r.a","kind":"create","values":[{"path":"/v","before":` + tc.before + `,"after":` +
			tc.after + `}]}`
		if got := showPlan(t, planOf(`"create":1`, 0, change)); !strings.Contains(got.Output, "/v: "+tc.want) {
			t.Errorf("%s: output = %q, error = %q, want %q", name, got.Output, got.Error, tc.want)
		}

		got := showPlan(t, planOf(`"create":1`, 0, change), "--output", "json")
		if strings.Contains(tc.after, long[:150]) != strings.Contains(got.Output, long[:150]) {
			t.Errorf("%s: the JSON output does not hold the whole value", name)
		}
	}
}

func TestJobPlanRefusesBadArguments(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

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
			t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

			// The server fails the test on each request.
			srv := serveCollectionCommands(t, nil)
			got := runCommand(t, "job plan", append([]string{"--server", srv.URL}, args...), "variable")
			checkCollectionResult(t, got, "", "run opendustpan job plan")
		})
	}
}

// TestJobPlanShowsAMaskedUnknownValue checks that the command says that an
// unknown value is masked, and whether the plan holds a part of it.
func TestJobPlanShowsAMaskedUnknownValue(t *testing.T) {
	t.Setenv("DUSTPAN_ADMIN_TOKEN", "")

	for side, want := range map[string]string{
		`{"state":"unknown"}`:                      "(unknown until the apply)",
		`{"state":"unknown","hiddenPart":true}`:    "(a part is unknown until the apply, and the plan holds the other part)",
		`{"state":"unknown","reason":"sensitive"}`: "(unknown until the apply, and masked: sensitive)",
		`{"state":"unknown","reason":"sensitive","hiddenPart":true}`: "(masked: sensitive, " +
			"and a part is unknown until the apply)",
	} {
		change := `{"address":"r.a","type":"r","kind":"create","values":[{"path":"/cfg","before":{"state":"absent"},` +
			`"after":` + side + `}]}`

		got := showPlan(t, planOf(`"create":1`, 0, change))
		if line := "/cfg: (no value) -> " + want + "\n"; got.Error != "" || !strings.Contains(got.Output, line) {
			t.Errorf("%s: output %q, error %q; want the line %q", side, got.Output, got.Error, line)
		}
	}
}
