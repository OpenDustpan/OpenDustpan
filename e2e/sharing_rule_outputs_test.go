//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// ruleChange is one PUT of the outputs of a sharing rule.
type ruleChange struct {
	path, version, body string
	want                int
	// key is the value of the Idempotency-Key header. An empty key sends none.
	key string
}

// changeRule sends c with the token of the admin and requires its status. It
// returns the answer.
func changeRule(t *testing.T, env *e2e.Env, c ruleChange) string {
	t.Helper()

	headers := map[string]string{"If-Match": c.version}
	if c.key != "" {
		headers["Idempotency-Key"] = c.key
	}

	var answer string

	env.APIStepWithHeaders(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "change a sharing rule", Method: http.MethodPut, Path: c.path, Body: c.body,
		Want: c.want, Scheme: "", Check: func(body string) error {
			answer = body

			return nil
		},
	}, headers)

	return answer
}

// saveZone gives the producer a new state with the outputs greeting, zone and
// secret. The state of zone is "plain" or "secret".
func saveZone(t *testing.T, env *e2e.Env, producer, state string) {
	t.Helper()

	if producer == "pulumi" {
		zone := `"z1"`
		if state == "secret" {
			zone = maskedOutput
		}

		saveStackOutputs(t, env, `"greeting":"hello","zone":`+zone+`,"secret":`+maskedOutput)

		return
	}

	mark := "false"
	if state == "secret" {
		mark = "true"
	}

	env.SeedTofuOutputs(t.Context(), t, `{"greeting":{"sensitive":false,"value":"hello","type":"string"},`+
		`"zone":{"sensitive":`+mark+`,"value":"z1","type":"string"},`+
		`"secret":{"sensitive":true,"value":"s3cr3t","type":"string"}}`)
}

// TestSharingRuleOutputs drives a sharing rule that names outputs. A running job
// of the other tool gets only these outputs. It gets the change of the list at
// its next read, and it loses an output that turns secret.
func TestSharingRuleOutputs(t *testing.T) {
	t.Parallel()

	for _, producer := range []string{"pulumi", "opentofu"} {
		t.Run(producer, func(t *testing.T) {
			t.Parallel()
			eachShareStore(t, func(t *testing.T, db e2e.Store) {
				t.Helper()
				checkRuleOutputs(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), db), producer)
			})
		})
	}
}

func checkRuleOutputs(t *testing.T, env *e2e.Env, producer string) {
	t.Helper()

	ctx := t.Context()
	seeded := seedSharedJob(t, env, producer)
	want := seeded.want

	saveZone(t, env, producer, "plain")

	unit := sharingAPI + e2e.Namespace + "/units/" + want.unitID
	wantJob := func(name string, plain map[string]string, secrets ...string) {
		t.Helper()

		got := shareAPI(
			ctx,
			t,
			env,
			shareCall{name, seeded.token, http.MethodGet, unit + "/outputs", "", http.StatusOK},
		)
		want.plain, want.secrets = plain, secrets
		checkNeutralOutputs(t, got, want)
	}
	zone := map[string]string{"zone": `"z1"`}

	saved := shareAPI(ctx, t, env, shareCall{
		"save a rule with a list", "", http.MethodPost, unit + "/sharing-rules",
		`{"consumer":"` + seeded.consumer + `","outputs":["zone","gone"]}`, http.StatusCreated,
	})

	var rule struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(saved), &rule); err != nil || rule.ID == "" {
		t.Fatalf("the saved rule has no ID: %v: %s", err, saved)
	}

	wantStates(t, saved, `{"name":"gone","state":"not-found"}`, `{"name":"zone","state":"plain"}`)
	wantJob("a job gets the named output", zone)

	one := unit + "/sharing-rules/" + rule.ID
	both := `{"outputs":["zone"],"secretOutputs":["secret"]}`
	change := ruleChange{path: one, version: `"1"`, body: both, want: http.StatusOK, key: "rule-change"}

	// A repeat with the key gets the first answer, although the version is old now.
	first := changeRule(t, env, change)
	if again := changeRule(t, env, change); again != first {
		t.Fatalf("the repeat answers %s, want %s", again, first)
	}

	changeRule(t, env, ruleChange{
		path: one, version: `"1"`, body: `{"outputs":["greeting"]}`, want: http.StatusPreconditionFailed, key: "",
	})
	wantJob("a job gets the name of a named secret", zone, "secret")

	saveZone(t, env, producer, "secret")
	wantJob("a job loses an output that turned secret", nil, "secret")

	now := shareAPI(ctx, t, env, shareCall{"read the rule", "", http.MethodGet, one, "", http.StatusOK})
	wantStates(t, now, `{"name":"zone","state":"secret"}`, `"valueDelivered":false`, `"secret-output-not-shared"`)
}

// wantStates requires each part in the JSON text of a rule.
func wantStates(t *testing.T, body string, parts ...string) {
	t.Helper()

	for _, part := range parts {
		if !strings.Contains(body, part) {
			t.Errorf("the rule has no %s: %s", part, body)
		}
	}
}
