//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

func TestManualTriggerJobOutputs(t *testing.T) {
	t.Parallel()
	eachShareStore(t, func(t *testing.T, db e2e.Store) {
		t.Helper()
		for _, holder := range []string{"saver", "caller"} {
			t.Run(holder, func(t *testing.T) {
				t.Parallel()
				manualTriggerOutputs(t, db, holder)
			})
		}
	})
}

func manualTriggerOutputs(t *testing.T, db e2e.Store, holder string) {
	t.Helper()
	ctx := t.Context()
	env := e2e.NewEnvWithSignIn(ctx, t, e2e.NoCLI(), db)
	saver := scopeIssuePerson(ctx, t, env, "trigger-saver")
	caller := scopeIssuePerson(ctx, t, env, "trigger-caller")
	person, grant := saver, grantTriggerAdmin(t, env, saver)
	callerGrant := grantTriggerAdmin(t, env, caller)
	if holder == "caller" {
		person, grant = caller, callerGrant
	}

	pool := makeLoopPool(t, env)
	plannerUnitSettings(t, env, pool)
	consumer := env.WorkspaceIDByName(ctx, t, loopUnit)
	producer := seedSharedStack(t, env)
	// The rule names no secret output, so the job does not get even the name.
	producer.secrets = nil
	sharingRule(ctx, t, env, ruleTarget{e2e.Namespace, producer.unitID, "opentofu:" + e2e.Namespace + "/" + loopUnit})

	job := fireOutputTrigger(t, env, consumer, saver, caller)
	token := manualOutputToken(t, env, pool, job)
	path := sharingAPI + e2e.Namespace + "/units/" + producer.unitID + "/outputs"
	read := func() string {
		t.Helper()
		got := shareAPI(
			ctx,
			t,
			env,
			shareCall{"manual trigger outputs", token, http.MethodGet, path, "", http.StatusOK},
		)
		checkNeutralOutputs(t, got, producer)
		var doc neutralOutputs
		if err := json.Unmarshal([]byte(got), &doc); err != nil {
			t.Fatal("cannot read the state ID")
		}
		return doc.StateID
	}
	state := read()

	// Keep the other grant and the whole-unit rule for the same job token.
	principalCall(ctx, t, env, principalStep{
		http.MethodDelete, "/api/server/grants/" + grant, "", http.StatusNoContent,
	}, nil)
	headers := hiddenManualOutputs(t, env, token, path)
	entry := manualOutputDenial(t, env, headers.Get("X-Request-ID"))
	if entry.JobID != job || entry.Subject != caller.principal.Subject || entry.ObjectID != producer.unitID {
		t.Fatal("the denial does not identify the job, caller and producer")
	}
	reason := "read of outputs denied by the check grant for " + consumer + ": a grant for the read is missing"
	if holder == "caller" {
		// The route checks the caller before the reader checks the saver.
		reason = "denied by policy on GET " + sharingAPI + "{namespace}/units/{unit_id}/outputs"
	}
	if entry.Reason != reason {
		t.Fatal("the audit entry gives the wrong reason for grant loss")
	}
	checkManualDenialData(t, env, headers, entry, state)
	checkOnlyManualJob(t, env, job)
	grantTriggerAdmin(t, env, person)
	if read() != state {
		t.Fatal("the state changed during the grant check")
	}
}

func hiddenManualOutputs(t *testing.T, env *e2e.Env, token, path string) http.Header {
	t.Helper()
	denied, err := env.ServerAPIHeadersAs(t.Context(), token, path)
	const hidden = `{"message":"unit not found","code":404,"errorCode":"unit.not-found"}` + "\n"
	if err != nil || denied.Status != http.StatusNotFound || denied.Body != hidden {
		t.Fatalf("got status %d after grant loss, want the exact hidden unit response", denied.Status)
	}
	if denied.Header.Values("ETag") != nil || denied.Header.Values("Location") != nil {
		t.Fatal("the refusal exposes a version or a location")
	}
	return denied.Header
}

func checkOnlyManualJob(t *testing.T, env *e2e.Env, job string) {
	t.Helper()
	status, body, err := env.APIStatus(t.Context(), http.MethodGet, sharingAPI+e2e.Namespace+"/jobs", "")
	var page struct {
		Jobs          []fireJob `json:"jobs"`
		Damaged       *int      `json:"damaged"`
		NextPageToken string    `json:"nextPageToken"`
	}
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &page) != nil ||
		page.Damaged == nil || *page.Damaged != 0 || page.NextPageToken != "" {
		t.Fatal("cannot verify the job list after the refusal")
	}
	if len(page.Jobs) != 1 || page.Jobs[0].ID != job {
		t.Fatal("want only the original job after the refusal")
	}
}

// Check the complete audit response, including fields outside auditListItem.
func checkManualDenialData(t *testing.T, env *e2e.Env, headers http.Header, entry *auditListItem, state string) {
	t.Helper()
	path := "/api/audit/entries/" + strconv.FormatInt(entry.Sequence, 10) + "?organization=" + e2e.Namespace
	status, body, err := env.APIStatus(t.Context(), http.MethodGet, path, "")
	var detail auditListItem
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &detail) != nil ||
		detail.RequestID != entry.RequestID || detail.Hash != entry.Hash {
		t.Fatal("cannot verify the denial audit entry")
	}
	raw, err := json.Marshal(headers)
	if err != nil {
		t.Fatal("cannot check the refusal headers")
	}
	// These output names and values come from seedSharedStack.
	headerText := string(raw)
	for _, value := range []string{state, "greeting", "hello", "secret", "c2VjcmV0", "updateRunning", "stateId"} {
		if strings.Contains(body, value) || strings.Contains(headerText, value) {
			t.Fatal("the denial exposes output data or state metadata")
		}
	}
}

func manualOutputToken(t *testing.T, env *e2e.Env, pool, job string) string {
	t.Helper()
	ctx := t.Context()
	runner := env.JoinFakeRunner(ctx, t, e2e.Namespace, pool, "builder-1")
	work := runner.Poll(ctx, t, pollWait)
	if work == nil || work.Job != job {
		t.Fatal("the runner did not receive the job of the manual fire")
	}
	session := env.OpenSession(ctx, t, runner.Handoff(ctx, t, work.Operation))
	return session.JobToken(ctx, t, session.Assignment.Steps[0].Name).Token
}

func grantTriggerAdmin(t *testing.T, env *e2e.Env, p *scopePerson) string {
	t.Helper()
	var grant e2eGrant
	principalCall(t.Context(), t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/grants",
		`{"subject":"principal:` + p.principal.ID + `","role":"admin"}`, http.StatusCreated,
	}, &grant)
	return grant.ID
}

func fireOutputTrigger(t *testing.T, env *e2e.Env, consumer string, saver, caller *scopePerson) string {
	t.Helper()
	ctx := t.Context()
	path := sharingAPI + e2e.Namespace + "/units/" + consumer + "/triggers"
	var saved triggerDoc
	env.APIStep(ctx, t, saver.token.Secret, e2e.APIStepSpec{
		UserAgent: triggersAgent,
		Scheme:    "token",
		Name:      "save the trigger",
		Method:    http.MethodPost,
		Path:      path,
		Body:      `{"kind":"schedule","frequency":{"preset":"daily"}}`,
		Want:      http.StatusCreated,
		Check:     decodeTrigger(&saved),
	})
	if saved.ID == "" || saved.LastSaver != saver.principal.Subject {
		t.Fatal("the trigger does not identify its saver")
	}
	body := shareAPI(
		ctx,
		t,
		env,
		shareCall{
			"fire by hand",
			caller.token.Secret,
			http.MethodPost,
			path + "/" + saved.ID + "/fire",
			"",
			http.StatusCreated,
		},
	)
	var fired fireDoc
	if err := json.Unmarshal([]byte(body), &fired); err != nil || fired.Job.ID == "" {
		t.Fatal("the manual fire returned no job")
	}
	return fired.Job.ID
}

func manualOutputDenial(t *testing.T, env *e2e.Env, request string) *auditListItem {
	t.Helper()
	entries := readAuditEntries(t.Context(), t, env, e2e.Namespace)
	var matches []*auditListItem
	for i := range entries {
		if entries[i].RequestID == request {
			matches = append(matches, &entries[i])
		}
	}
	if request == "" || len(matches) != 1 {
		t.Fatalf("got %d audit entries, want one for the denied request", len(matches))
	}
	e := matches[0]
	if e.Action != "unit:read-outputs" || e.Outcome != "denied" ||
		e.Object != "pulumi:"+e2e.Namespace+"/"+e2e.Project+"/"+shareProducer {
		t.Fatal("wrong action, outcome or producer in the denial audit")
	}
	if e.Version != "" || e.ValuePath != "" || e.ValueCount != nil || len(e.Changes) != 0 {
		t.Fatal("the denial audit contains output metadata")
	}
	return e
}
