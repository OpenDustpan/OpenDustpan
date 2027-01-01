//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/gate"
)

// brokenCondition is valid for the gate route, and it gives an error at each
// evaluation, because the sum is over the range of a number.
const brokenCondition = `context.operation.kind == "lock" && 9223372036854775807 + 1 > 0`

// breakGlassConfig is the project of the http backend with the header of a
// break-glass pass. The value of the header is an argument.
const breakGlassConfig = `terraform {
  backend "http" {
    address        = %q
    lock_address   = %q
    unlock_address = %q
    headers = {
      "X-Dustpan-Break-Glass-Pass" = %q
    }
  }
}

output "greeting" {
  value = "hello"
}
`

// recordIDPattern finds the decision record that a refusal names.
var recordIDPattern = regexp.MustCompile(`gdr-[a-z0-9]{20}`)

// runTofuHTTPBreakGlass proves, with the real OpenTofu CLI, the break-glass for
// a gate in error at state.write. A gate in error stops an apply. A person with
// the role gate-breaker gets a pass for the refused write in a console session with a
// fresh sign-in, and the next apply with the header of the pass goes on. The
// same pass does not work again, and a site administrator with no grant of the
// role gets no pass.
func runTofuHTTPBreakGlass(t *testing.T, env *e2e.Env, address string) {
	t.Helper()

	if e2e.UseBinaryServer() {
		t.Log("skip the break-glass steps: the gate steps need the in-process server")

		return
	}

	ctx := t.Context()
	person := breakGlassPerson(t, env)
	backendEnv := []string{
		"TF_HTTP_USERNAME=dustpan", "TF_HTTP_PASSWORD=" + env.PersonalToken(ctx, t, person, "break-glass").Secret,
	}

	must(t, env.PutGate(ctx, t, stateWriteGate(
		t, "http-broken-e2e", brokenCondition, gate.OutcomeDeny, gate.ModeEnforce,
	)))

	apply := func(name string, fail bool) {
		t.Helper()

		env.Step(ctx, t, e2e.StepSpec{
			Check: nil, Name: name,
			Args: []string{"apply", "-input=false", "-auto-approve", "-no-color", "-lock-timeout=0s"},
			Env:  backendEnv, Stdin: "", Fail: fail, Redact: false,
		})
	}

	const refused = "break-glass: apply stops at a gate in error"

	apply(refused, true)

	record := refusedRecord(t, env, refused)
	path := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/decision-records/" + record + "/break-glass"
	ask := e2e.SessionRequest{Method: http.MethodPost, Path: path, Body: `{"reason":"incident 42: the gate is broken"}`}

	if status, body := env.FreshAdminAPIStatus(ctx, t, ask); status != http.StatusForbidden {
		t.Fatalf("pass for an administrator with no break-glass role = %d, want 403: %s", status, body)
	}

	status, body := env.FreshSession(ctx, t, person)(ask)
	if status != http.StatusCreated {
		t.Fatalf("pass for the person = %d, want 201: %s", status, body)
	}

	var pass struct {
		ID            string `json:"id"`
		OperationKind string `json:"operationKind"`
	}
	if err := json.Unmarshal([]byte(body), &pass); err != nil || pass.ID == "" || pass.OperationKind != "lock" {
		t.Fatalf("pass = %+v (%v), want an ID and the operation kind lock: %s", pass, err, body)
	}

	// One refusal gives one pass.
	if status, body = env.FreshSession(ctx, t, person)(ask); status != http.StatusConflict ||
		!strings.Contains(body, "gate.pass-issued") {
		t.Fatalf("second pass for one refused write = %d, want 409 gate.pass-issued: %s", status, body)
	}

	writeBreakGlassConfig(t, env, address, pass.ID)
	env.Step(ctx, t, e2e.StepSpec{
		Check: nil, Name: "break-glass: init with the header of the pass",
		Args: []string{"init", "-reconfigure", "-input=false", "-no-color"}, Env: backendEnv, Stdin: "",
		Fail: false, Redact: false,
	})

	apply("break-glass: apply goes on with the pass", false)

	const again = "break-glass: apply with the used pass stops"

	apply(again, true)
	refusedRecord(t, env, again)

	must(t, env.DeleteGate(ctx, t, gateScope(t), "http-broken-e2e"))
	writeTofuHTTPConfig(t, env.ProjectDir(), address)
	env.Step(ctx, t, e2e.StepSpec{
		Check: nil, Name: "break-glass: init with no header",
		Args: []string{"init", "-reconfigure", "-input=false", "-no-color"}, Env: backendEnv, Stdin: "",
		Fail: false, Redact: false,
	})
}

// breakGlassPerson makes a person that can write in the namespace and that
// holds the role with the break-glass action, and returns its ID.
func breakGlassPerson(t *testing.T, env *e2e.Env) string {
	t.Helper()

	ctx := t.Context()

	var person struct {
		ID string `json:"id"`
	}
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("glass@example.com") + `","kind":"person"}`, http.StatusCreated,
	}, &person)

	bootstrapCall(t, env, http.MethodPost, "/api/server/namespaces/"+e2e.Namespace+"/grants",
		`{"subject":"principal:`+person.ID+`","role":"admin"}`)

	// A site administrator, who does not hold the break-glass, gives it.
	status, body := env.FreshAdminAPIStatus(ctx, t, e2e.SessionRequest{
		Method: http.MethodPost, Path: "/api/server/namespaces/" + e2e.Namespace + "/grants",
		Body: `{"subject":"principal:` + person.ID + `","role":"gate-breaker"}`,
	})
	if status != http.StatusCreated {
		t.Fatalf("grant of gate-breaker by a site administrator = %d, want 201: %s", status, body)
	}

	return person.ID
}

// refusedRecord returns the decision record that the refused LOCK of the step
// names.
func refusedRecord(t *testing.T, env *e2e.Env, step string) string {
	t.Helper()

	entries := env.Recorder.Entries()
	for i := range entries {
		e := &entries[i]
		if e.Step != step || e.Method != "LOCK" {
			continue
		}

		id := recordIDPattern.FindString(e.ResponseBody)
		if e.Status != http.StatusForbidden || id == "" || !strings.Contains(e.ResponseBody, "gate.rule-failed") {
			t.Fatalf("LOCK of %q = %d %s, want 403 gate.rule-failed with a decision record", step, e.Status,
				e.ResponseBody)
		}

		return id
	}

	t.Fatalf("step %q sent no LOCK", step)

	return ""
}

func writeBreakGlassConfig(t *testing.T, env *e2e.Env, address, pass string) {
	t.Helper()

	content := fmt.Sprintf(breakGlassConfig, address, address, address, pass)
	if err := os.WriteFile(filepath.Join(env.ProjectDir(), "main.tf"), []byte(content), 0o600); err != nil {
		t.Fatalf("write the http backend configuration: %v", err)
	}
}
