//go:build e2e

package e2e_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/notify"
)

// sinksAgent is the User-Agent of the sink API requests.
const sinksAgent = "opendustpan-e2e-sinks"

// sinksBase is the sink route of the scenario namespace.
const sinksBase = "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/sinks"

// sinkChatMarker stands for the token in the URL of a chat webhook. No answer
// and no audit entry may hold it.
const sinkChatMarker = "e2e-chat-token-4711"

var errSinkAnswer = errors.New("the sink answer is not the expected one")

// sinkKeyField is the field with the value of a signing key. Only the answer
// that makes a key has it. The field signingKeys lists IDs and is no secret.
const sinkKeyField = `"signingKey":`

var sinkKeyPattern = regexp.MustCompile(`"signingKey":"([0-9a-f]{64})"`)

// sinkDoc is the part of a sink answer that the steps read.
type sinkDoc struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Target  string `json:"target"`
	URLSet  bool   `json:"urlSet"`
	Version int64  `json:"version"`
}

// TestNotificationSinksAPI drives the sink routes with the real server, on each
// store. No CLI calls these routes. The steps make a signed webhook and a chat
// webhook, send the test message, change and delete them, and prove that the
// URL of a chat webhook and the signing key of a webhook show in no later
// answer or audit entry, and that the outbound address rules refuse a URL on
// the machine of the server. A receiver on the machine of the server is out
// of reach by design, so the test message of the steps goes to a host name
// that does not resolve and the result is the class temporary.
func TestNotificationSinksAPI(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnv(t.Context(), t, e2e.NoCLI(), store)

			sinksScenario(t, env)
		})
	}
}

// sinkCall is one request of a step. The builder methods set the optional
// fields.
type sinkCall struct {
	name   string
	method string
	path   string
	body   string
	key    string
	want   int
	check  func(string) error
}

// sinkRequest returns a request with no body, no key and no check.
func sinkCase(name, method, path string, want int) sinkCall {
	return sinkCall{name: name, method: method, path: path, body: "", key: "", want: want, check: nil}
}

// withBody returns c with a body.
func (c sinkCall) withBody(body string) sinkCall {
	c.body = body

	return c
}

// withKey returns c with the Idempotency-Key header.
func (c sinkCall) withKey(key string) sinkCall {
	c.key = key

	return c
}

// checking returns c with a check of the answer.
func (c sinkCall) checking(check func(string) error) sinkCall {
	c.check = check

	return c
}

// sinkStep runs one sink request as principal A.
func sinkStep(t *testing.T, env *e2e.Env, c sinkCall) {
	t.Helper()

	sinkStepAs(t, env, env.TokenA(), c)
}

// sinkStepAs is sinkStep with the access token of another principal.
func sinkStepAs(t *testing.T, env *e2e.Env, token string, c sinkCall) {
	t.Helper()

	headers := map[string]string{}
	if c.key != "" {
		headers["Idempotency-Key"] = c.key
	}

	env.APIStepWithHeadersAs(t.Context(), t, token, e2e.APIStepSpec{
		UserAgent: sinksAgent, Name: c.name, Method: c.method, Path: c.path, Body: c.body, Want: c.want, Check: c.check,
		Scheme: "token",
	}, headers)
}

func sinksScenario(t *testing.T, env *e2e.Env) {
	t.Helper()

	var hook, chat sinkDoc

	var key string

	hookBody := `{"kind":"webhook","name":"Operations","target":"https://hooks.example.invalid/dustpan/` + sinkChatMarker + `?token=` +
		sinkChatMarker + `"}`
	chatBody := `{"kind":"chat","platform":"slack","name":"Ops channel",` +
		`"url":"https://hooks.slack.com/services/T000/B000/` + sinkChatMarker + `"}`

	sinkStep(t, env, sinkCase("a webhook on the machine of the server is refused", http.MethodPost, sinksBase,
		http.StatusBadRequest).
		withBody(`{"kind":"webhook","name":"Local","target":"https://127.0.0.1:9443/hook-`+sinkChatMarker+`"}`).
		checking(sinkNeverContains(sinkChatMarker, "127.0.0.1")))
	sinkStep(t, env, sinkCase("a webhook on the metadata address is refused", http.MethodPost, sinksBase,
		http.StatusBadRequest).withBody(`{"kind":"webhook","name":"Meta","target":"https://169.254.169.254/latest"}`))
	sinkStep(t, env, sinkCase("make a signed webhook", http.MethodPost, sinksBase, http.StatusCreated).
		withBody(hookBody).checking(func(body string) error {
		if err := sinkNeverContains(sinkChatMarker, "/dustpan", "token=")(body); err != nil {
			return err
		}

		return rememberSink(body, &hook, &key)
	}))
	sinkStep(t, env, sinkCase("make a chat webhook", http.MethodPost, sinksBase, http.StatusCreated).
		withBody(chatBody).checking(func(body string) error { return rememberSink(body, &chat, nil) }))

	if hook.Target != "hooks.example.invalid" || !hook.URLSet {
		t.Fatalf("webhook target = %q and urlSet = %t, want the host only and a sealed URL", hook.Target, hook.URLSet)
	}

	if hook.ID == "" || chat.ID == "" || !chat.URLSet || chat.Target != "hooks.slack.com" {
		t.Fatalf("sinks = %+v, %+v, want a webhook and a chat sink with the host as target", hook, chat)
	}

	sinkReadSteps(t, env, hook, chat, key)
	sinkTestSteps(t, env, hook, key)
	sinkKeyedSteps(t, env)
	sinkAuditStep(t, env, key)
	sinkMemberStep(t, env, hook)

	t.Run("subscriptions", func(t *testing.T) { subscriptionSteps(t, env, hook) })

	sinkKeyRotationSteps(t, env, hook, chat)

	sinkStep(t, env, sinkCase("delete the webhook", http.MethodDelete, sinksBase+"/"+hook.ID, http.StatusNoContent))
	sinkStep(t, env, sinkCase("the deleted webhook is gone", http.MethodGet, sinksBase+"/"+hook.ID,
		http.StatusNotFound))
	sinkStep(t, env, sinkCase("delete the chat sink", http.MethodDelete, sinksBase+"/"+chat.ID,
		http.StatusNoContent))
}

// sinkKeyRotationSteps adds a second signing key to the webhook and deletes the
// first one. It needs no receiver, so it runs against the server binary too.
func sinkKeyRotationSteps(t *testing.T, env *e2e.Env, hook, chat sinkDoc) {
	t.Helper()

	var before, added sinkKeysDoc

	path := sinksBase + "/" + hook.ID

	sinkStep(t, env, sinkCase("read the signing key IDs", http.MethodGet, path, http.StatusOK).
		checking(func(body string) error { return json.Unmarshal([]byte(body), &before) }))

	if len(before.SigningKeys) != 1 {
		t.Fatalf("the webhook lists %d signing keys, want 1", len(before.SigningKeys))
	}

	oldKey := before.SigningKeys[0].ID

	sinkStep(t, env, sinkCase("a chat sink has no signing keys", http.MethodPost,
		sinksBase+"/"+chat.ID+"/signing-keys", http.StatusUnprocessableEntity))
	sinkStep(t, env, sinkCase("add a signing key", http.MethodPost, path+"/signing-keys", http.StatusCreated).
		checking(func(body string) error { return json.Unmarshal([]byte(body), &added) }))

	if added.SigningKey == "" {
		t.Fatal("the answer to the new signing key holds no key")
	}

	sinkStep(t, env, sinkCase("delete the first signing key", http.MethodDelete, path+"/signing-keys/"+oldKey,
		http.StatusNoContent))
	sinkStep(t, env, sinkCase("the webhook keeps only the new signing key", http.MethodGet, path, http.StatusOK).
		checking(func(body string) error {
			var after sinkKeysDoc
			if err := json.Unmarshal([]byte(body), &after); err != nil {
				return fmt.Errorf("decode sink: %w", err)
			}

			if len(after.SigningKeys) != 1 || after.SigningKeys[0].ID == oldKey {
				return fmt.Errorf("%w: want one key that is not %s in %s", errSinkAnswer, oldKey, body)
			}

			return sinkNeverContains(added.SigningKey, sinkKeyField)(body)
		}))
}

// rememberSink decodes a sink answer into into, and the signing key into
// keyInto when it is set.
func rememberSink(body string, into *sinkDoc, keyInto *string) error {
	if err := json.Unmarshal([]byte(body), into); err != nil {
		return fmt.Errorf("decode sink: %w", err)
	}

	if keyInto == nil {
		return nil
	}

	m := sinkKeyPattern.FindStringSubmatch(body)
	if m == nil {
		return fmt.Errorf("%w: no signing key in %s", errSinkAnswer, body)
	}

	*keyInto = m[1]

	return nil
}

// sinkReadSteps lists, reads and changes the sinks.
func sinkReadSteps(t *testing.T, env *e2e.Env, hook, chat sinkDoc, key string) {
	t.Helper()

	sinkStep(t, env, sinkCase("the list holds both and no secret", http.MethodGet, sinksBase, http.StatusOK).
		checking(func(body string) error {
			if !strings.Contains(body, hook.ID) || !strings.Contains(body, chat.ID) {
				return fmt.Errorf("%w: both sinks are not in %s", errSinkAnswer, body)
			}

			return sinkNeverContains(sinkChatMarker, key, sinkKeyField, "/dustpan", "token=")(body)
		}))
	sinkStep(t, env, sinkCase("read the webhook", http.MethodGet, sinksBase+"/"+hook.ID, http.StatusOK).
		checking(sinkNeverContains(sinkChatMarker, key, sinkKeyField, "/dustpan", "token=")))
	sinkStep(t, env, sinkCase("read the chat sink", http.MethodGet, sinksBase+"/"+chat.ID, http.StatusOK).
		checking(sinkNeverContains(sinkChatMarker, "/services/")))
	sinkStep(t, env, sinkCase("rename the webhook", http.MethodPut, sinksBase+"/"+hook.ID, http.StatusOK).
		withBody(`{"version":1,"name":"Operations team"}`))
	sinkStep(t, env, sinkCase("a stale version is refused", http.MethodPut, sinksBase+"/"+hook.ID,
		http.StatusConflict).withBody(`{"version":1,"name":"Again"}`))
	sinkStep(t, env, sinkCase("set a new URL of the webhook", http.MethodPut, sinksBase+"/"+hook.ID, http.StatusOK).
		withBody(`{"version":2,"name":"Operations team","target":"https://hooks.example.invalid/second/`+
			sinkChatMarker+`"}`).
		checking(sinkNeverContains(sinkChatMarker, "/second", key, sinkKeyField)))
}

// sinkHasError checks that the answer is an error with this errorCode and this
// message.
func sinkHasError(answer, code, message string) error {
	var doc struct {
		Message   string `json:"message"`
		ErrorCode string `json:"errorCode"`
	}

	if err := json.Unmarshal([]byte(answer), &doc); err != nil {
		return fmt.Errorf("%w: read the error: %w", errSinkAnswer, err)
	}

	if doc.ErrorCode != code || doc.Message != message {
		return fmt.Errorf("%w: errorCode %q, message %q; want %q, %q", errSinkAnswer, doc.ErrorCode, doc.Message,
			code, message)
	}

	return nil
}

// sinkNeverContains returns a check that the answer holds none of the texts.
func sinkNeverContains(texts ...string) func(string) error {
	return func(body string) error {
		for _, text := range texts {
			if strings.Contains(body, text) {
				return fmt.Errorf("%w: the answer holds %q: %s", errSinkAnswer, text, body)
			}
		}

		return nil
	}
}

// sinkTestSteps sends the test message of both sinks.
func sinkTestSteps(t *testing.T, env *e2e.Env, hook sinkDoc, key string) {
	t.Helper()

	sinkStep(t, env, sinkCase("send the test message of the webhook", http.MethodPost,
		sinksBase+"/"+hook.ID+"/test", http.StatusOK).checking(func(body string) error {
		var res struct {
			Delivered bool   `json:"delivered"`
			Class     string `json:"class"`
			Message   string `json:"message"`
		}

		if err := json.Unmarshal([]byte(body), &res); err != nil {
			return fmt.Errorf("decode test result: %w", err)
		}

		// The host name does not resolve, so the message does not arrive.
		if res.Delivered || res.Class != "temporary" || res.Message == "" {
			return fmt.Errorf("%w: test result %s, want the class temporary", errSinkAnswer, body)
		}

		return sinkNeverContains("example.invalid", key, "hooks")(body)
	}))
	// A chat sink has a sender for each platform, and its test goes to the real
	// host of the platform. The test of a Slack sink is in TestSlackSink, with a
	// receiver on the machine of the test.
	sinkStep(t, env, sinkCase("the test of an unknown sink", http.MethodPost, sinksBase+"/snk-doesnotexist/test",
		http.StatusNotFound))
}

// sinkKeyedSteps proves that a key makes one sink, and that a replay of a
// create does not answer the signing key again.
func sinkKeyedSteps(t *testing.T, env *e2e.Env) {
	t.Helper()

	body := `{"kind":"webhook","name":"Keyed","target":"https://keyed.example.invalid/hook"}`

	var made sinkDoc

	sinkStep(t, env, sinkCase("make a webhook with an idempotency key", http.MethodPost, sinksBase,
		http.StatusCreated).withBody(body).withKey("e2e-sink-key").
		checking(func(answer string) error { return json.Unmarshal([]byte(answer), &made) }))
	sinkStep(t, env, sinkCase("the same create with the same key names the sink and not the key", http.MethodPost,
		sinksBase, http.StatusConflict).withBody(body).withKey("e2e-sink-key").checking(func(answer string) error {
		if !strings.Contains(answer, "request.idempotency-key-replayed-secret") ||
			!strings.Contains(answer, made.ID) || sinkKeyPattern.MatchString(answer) {
			return fmt.Errorf("%w: replay %s", errSinkAnswer, answer)
		}

		return nil
	}))
	sinkStep(t, env, sinkCase("the same key with another body is refused", http.MethodPost, sinksBase,
		http.StatusUnprocessableEntity).
		withBody(`{"kind":"webhook","name":"Other","target":"https://other.example.invalid/hook"}`).
		withKey("e2e-sink-key"))
	sinkStep(t, env, sinkCase("delete the keyed webhook", http.MethodDelete, sinksBase+"/"+made.ID,
		http.StatusNoContent).withKey("e2e-sink-delete"))
}

// sinkAuditStep reads the audit log of the namespace and proves that it holds
// the sink actions and no secret.
func sinkAuditStep(t *testing.T, env *e2e.Env, key string) {
	t.Helper()

	status, body, err := env.APIStatus(t.Context(), http.MethodGet,
		"/api/audit/entries?organization="+e2e.Namespace, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list audit entries = %d, %v (%s)", status, err, body)
	}

	for _, action := range []string{"sink:create", "sink:update", "sink:test"} {
		if !strings.Contains(body, `"action":"`+action+`"`) {
			t.Errorf("audit log holds no entry with the action %s", action)
		}
	}

	for _, secret := range []string{sinkChatMarker, key, "example.invalid", "hooks.slack.com"} {
		if strings.Contains(body, secret) {
			t.Errorf("audit log holds %q", secret)
		}
	}
}

// sinkMemberStep proves that a member without the action cannot make a sink.
func sinkMemberStep(t *testing.T, env *e2e.Env, hook sinkDoc) {
	t.Helper()

	token, ok := env.MemberToken()
	if !ok {
		return
	}

	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, sinksBase, `{"kind":"webhook","name":"x","target":"https://x.example.invalid/"}`},
		{http.MethodPost, sinksBase + "/" + hook.ID + "/test", ""},
		{http.MethodDelete, sinksBase + "/" + hook.ID, ""},
	} {
		status, body, err := env.ServerAPIStatusAs(t.Context(), token, c.method, c.path, c.body)
		if err != nil || status != http.StatusForbidden {
			t.Errorf("member %s %s = %d, %v (%s), want 403", c.method, c.path, status, err, body)
		}
	}
}

// subscriptionsBase is the subscription route of the scenario namespace.
const subscriptionsBase = "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/subscriptions"

// deliveriesBase is the delivery route of the scenario namespace.
const deliveriesBase = "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/deliveries"

// subscriptionDoc is the part of a subscription answer that the steps read.
type subscriptionDoc struct {
	ID        string `json:"id"`
	Sink      string `json:"sink"`
	State     string `json:"state"`
	CreatedBy string `json:"createdBy"`
	Version   int64  `json:"version"`
}

// deliveryPage is the part of a history answer that the steps read.
type deliveryPage struct {
	Deliveries []deliveryEntry `json:"deliveries"`
}

type deliveryEntry struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

// deliveryStates reads the history answer and returns the state of each
// delivery by its ID.
func deliveryStates(body string) (map[string]string, error) {
	var page deliveryPage

	if err := json.Unmarshal([]byte(body), &page); err != nil {
		return nil, fmt.Errorf("decode history: %w", err)
	}

	out := map[string]string{}
	for _, d := range page.Deliveries {
		out[d.ID] = d.State
	}

	return out, nil
}

// subscriptionSteps drives the subscription and delivery routes with the real
// server: make a subscription to a sink, read it, read its delivery history,
// send a delivery again, change it and delete it. The server has no
// dispatcher yet, so the steps store their deliveries through the notification
// store of the in-process server.
func subscriptionSteps(t *testing.T, env *e2e.Env, hook sinkDoc) {
	t.Helper()

	// A subscription keeps the stable ID of the stored principal that writes it,
	// and the bootstrap administrator token has no principal record, so the
	// writes go with a stored member that holds the admin role. The server
	// binary knows only the bootstrap administrator tokens, so it skips them.
	if e2e.UseBinaryServer() {
		env.SkipScenario(t, "subscription steps", "a subscription needs a stored principal; the binary server has none")

		return
	}

	member := env.SeedMember(t.Context(), t, e2e.Namespace, "admin")

	sub := subscriptionMakeSteps(t, env, member, hook)
	history := subscriptionsBase + "/" + sub.ID + "/deliveries"

	sinkStep(t, env, sinkCase("read the subscription", http.MethodGet, subscriptionsBase+"/"+sub.ID, http.StatusOK))
	sinkStep(t, env, sinkCase("the history starts empty", http.MethodGet, history, http.StatusOK).
		checking(func(body string) error {
			states, err := deliveryStates(body)
			if err != nil || len(states) != 0 {
				return fmt.Errorf("%w: history %s: %w", errSinkAnswer, body, err)
			}

			return nil
		}))

	// The redeliver steps store deliveries through the notification store of
	// the in-process server. No route makes a delivery, and the server binary
	// holds its database open, so a binary run cannot seed one. Only these steps
	// skip there. The other steps of the subscription keep their coverage.
	delivered := ""

	if e2e.UseBinaryServer() {
		env.SkipScenario(t, "notification redeliver steps", "a seeded delivery needs the in-process server")
	} else {
		delivered = redeliverSteps(t, env, sub, history)
	}

	sinkStepAs(t, env, member, sinkCase("a stale version is refused", http.MethodPut, subscriptionsBase+"/"+sub.ID,
		http.StatusConflict).withBody(`{"version":9,"sink":"`+hook.ID+`","state":"active"}`))
	sinkStepAs(t, env, member, sinkCase("suspend the subscription", http.MethodPut, subscriptionsBase+"/"+sub.ID,
		http.StatusOK).withBody(`{"version":1,"sink":"`+hook.ID+`","state":"suspended"}`).
		checking(func(body string) error {
			if !strings.Contains(body, `"state":"suspended"`) || !strings.Contains(body, `"reason":`) {
				return fmt.Errorf("%w: %s", errSinkAnswer, body)
			}

			return nil
		}))

	subscriptionAuditStep(t, env, sub.ID, delivered)

	sinkStepAs(t, env, member, sinkCase("delete the subscription", http.MethodDelete, subscriptionsBase+"/"+sub.ID,
		http.StatusNoContent))
	sinkStep(t, env, sinkCase("the deleted subscription is gone", http.MethodGet, subscriptionsBase+"/"+sub.ID,
		http.StatusNotFound))
	sinkStep(t, env, sinkCase("the history of the deleted subscription is gone", http.MethodGet, history,
		http.StatusNotFound))

	subscriptionFilterSteps(t, env, member, hook)
}

// makeNotifyWorkspace makes the workspace name through the TFE-compatible API
// and returns its stable ID from the unit list.
func makeNotifyWorkspace(t *testing.T, env *e2e.Env, name string) string {
	t.Helper()

	status, body, err := env.TFEStatus(t.Context(), env.TokenA(), http.MethodPost,
		"/api/v2/organizations/"+e2e.Namespace+"/workspaces",
		`{"data":{"type":"workspaces","attributes":{"name":"`+name+`"}}}`)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("create workspace %s = %d, %v: %s", name, status, err, body)
	}

	status, body, err = env.ServerAPIStatusAs(t.Context(), env.TokenA(), http.MethodGet,
		"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/units", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list the units = %d, %v: %s", status, err, body)
	}

	var list unitListDoc
	if err = json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("decode the unit list: %v: %s", err, body)
	}

	for _, u := range list.Units {
		if u.Name == name {
			return u.UnitID
		}
	}

	t.Fatalf("the unit list holds no unit %q: %s", name, body)

	return ""
}

// subscriptionFilterSteps makes a workspace, subscribes to it by its stable ID
// and to each stack by the tool, and shows that a pattern and an unknown ID
// are refused.
func subscriptionFilterSteps(t *testing.T, env *e2e.Env, member string, hook sinkDoc) {
	t.Helper()

	const name = "notify-network"

	unitID := makeNotifyWorkspace(t, env, name)

	var sub subscriptionDoc

	filter := `{"objects":[{"kind":"unit","id":"` + unitID + `"}],"tools":["pulumi"]}`
	sinkStepAs(t, env, member, sinkCase("subscribe to a workspace by its stable ID", http.MethodPost,
		subscriptionsBase, http.StatusCreated).withBody(`{"sink":"`+hook.ID+`","filter":`+filter+`}`).
		checking(func(answer string) error {
			want := `"reference":"opentofu:` + e2e.Namespace + `/` + name + `"`
			if !strings.Contains(answer, `"id":"`+unitID+`"`) || !strings.Contains(answer, want) ||
				!strings.Contains(answer, `"tools":["pulumi"]`) {
				return fmt.Errorf("%w: the filter does not hold the unit, its reference and the tool: %s",
					errSinkAnswer, answer)
			}

			return json.Unmarshal([]byte(answer), &sub)
		}))
	sinkStepAs(t, env, member, sinkCase("a filter entry with a pattern is refused", http.MethodPost,
		subscriptionsBase, http.StatusBadRequest).
		withBody(`{"sink":"`+hook.ID+`","filter":{"objects":["opentofu:`+e2e.Namespace+`/*"]}}`).
		checking(func(answer string) error {
			if !strings.Contains(answer, "sink.subscription-invalid") || !strings.Contains(answer, "filter.tools") {
				return fmt.Errorf("%w: %s", errSinkAnswer, answer)
			}

			return nil
		}))
	sinkStepAs(t, env, member, sinkCase("a filter entry with an unknown unit ID is refused", http.MethodPost,
		subscriptionsBase, http.StatusNotFound).
		withBody(`{"sink":"`+hook.ID+`","filter":{"objects":[{"kind":"unit","id":"ws-doesnotexist00000000"}]}}`).
		checking(func(answer string) error {
			if !strings.Contains(answer, "sink.subscription-object-not-found") {
				return fmt.Errorf("%w: %s", errSinkAnswer, answer)
			}

			return nil
		}))
	sinkStepAs(t, env, member, sinkCase("delete the subscription of the workspace", http.MethodDelete,
		subscriptionsBase+"/"+sub.ID, http.StatusNoContent))
}

// subscriptionMakeSteps makes the subscription of the scenario with a key, and
// reads the list. It returns the subscription.
func subscriptionMakeSteps(t *testing.T, env *e2e.Env, member string, hook sinkDoc) subscriptionDoc {
	t.Helper()

	var sub subscriptionDoc

	body := `{"sink":"` + hook.ID + `","filter":{"types":["lock.*"],"minSeverity":"warning"}}`

	sinkStepAs(
		t,
		env,
		member,
		sinkCase("a subscription to an unknown sink is refused", http.MethodPost, subscriptionsBase,
			http.StatusUnprocessableEntity).withBody(`{"sink":"snk-doesnotexist"}`).
			checking(func(answer string) error {
				if !strings.Contains(answer, "sink.subscription-sink-not-found") {
					return fmt.Errorf("%w: %s", errSinkAnswer, answer)
				}

				return nil
			}),
	)
	sinkStepAs(t, env, member, sinkCase("make a subscription", http.MethodPost, subscriptionsBase, http.StatusCreated).
		withBody(body).withKey("e2e-subscription-key").
		checking(func(answer string) error { return json.Unmarshal([]byte(answer), &sub) }))
	sinkStepAs(
		t,
		env,
		member,
		sinkCase("the same create with the same key answers the same subscription", http.MethodPost,
			subscriptionsBase, http.StatusCreated).withBody(body).withKey("e2e-subscription-key").
			checking(func(answer string) error {
				if !strings.Contains(answer, sub.ID) {
					return fmt.Errorf("%w: the replay does not name %s: %s", errSinkAnswer, sub.ID, answer)
				}

				return nil
			}),
	)

	if sub.ID == "" || sub.Sink != hook.ID || sub.State != "active" || sub.CreatedBy == "" || sub.Version != 1 {
		t.Fatalf("subscription = %+v, want an active version 1 subscription to %s", sub, hook.ID)
	}

	sinkStep(t, env, sinkCase("the list holds one subscription", http.MethodGet, subscriptionsBase, http.StatusOK).
		checking(func(answer string) error {
			if strings.Count(answer, `"id":"sub-`) != 1 || !strings.Contains(answer, sub.ID) {
				return fmt.Errorf("%w: the list is not the one subscription: %s", errSinkAnswer, answer)
			}

			return nil
		}))

	return sub
}

// redeliveredBody checks that the answer of a redelivery is the pending delivery with
// the host of its destination.
func redeliveredBody(body string) error {
	if !strings.Contains(body, `"state":"pending"`) || !strings.Contains(body, `"sinkHost":"`) {
		return fmt.Errorf("%w: a redelivery shows the pending delivery and its host: %s", errSinkAnswer, body)
	}

	return nil
}

// redeliverSteps stores a pending delivery, a delivery that stopped long ago
// and a delivery that stopped just now, reads the history in pages, and sends
// the long-stopped delivery again with a key. It returns the ID of the
// delivery that it sent again.
func redeliverSteps(t *testing.T, env *e2e.Env, sub subscriptionDoc, history string) string {
	t.Helper()

	seed := e2e.DeliverySeed{
		Subscription:  sub.ID,
		Sink:          sub.Sink,
		Principal:     e2e.MemberPrincipalID,
		State:         notify.DeliveryPending,
		StoppedBefore: 0,
	}
	pending := env.SeedDelivery(t.Context(), t, seed)

	seed.State = notify.DeliveryDone
	seed.StoppedBefore = notify.MaxRetryWait + time.Minute
	delivered := env.SeedDelivery(t.Context(), t, seed)

	seed.StoppedBefore = 0
	stoppedNow := env.SeedDelivery(t.Context(), t, seed)

	sinkStep(t, env, sinkCase("the history has a next page", http.MethodGet, history+"?pageSize=1", http.StatusOK).
		checking(func(body string) error {
			if !strings.Contains(body, `"nextPageToken":"`) || strings.Contains(body, `"nextPageToken":""`) {
				return fmt.Errorf("%w: a page of 1 of 3 deliveries has a next page token: %s", errSinkAnswer, body)
			}

			return nil
		}))
	sinkStep(t, env, sinkCase("a pending delivery cannot be sent again", http.MethodPost,
		deliveriesBase+"/"+pending+"/redeliver", http.StatusConflict).checking(func(body string) error {
		if !strings.Contains(body, "sink.delivery-not-redeliverable") {
			return fmt.Errorf("%w: %s", errSinkAnswer, body)
		}

		return nil
	}))
	sinkStep(t, env, sinkCase("an unknown delivery is not found", http.MethodPost,
		deliveriesBase+"/dlv-doesnotexist/redeliver", http.StatusNotFound))
	sinkStep(t, env, sinkCase("a delivery that stopped just now cannot be sent again yet", http.MethodPost,
		deliveriesBase+"/"+stoppedNow+"/redeliver", http.StatusTooManyRequests).checking(func(body string) error {
		if !strings.Contains(body, "sink.delivery-too-soon") {
			return fmt.Errorf("%w: %s", errSinkAnswer, body)
		}

		return nil
	}))
	sinkStep(t, env, sinkCase(
		"send the delivered delivery again",
		http.MethodPost,
		deliveriesBase+"/"+delivered+"/redeliver",
		http.StatusOK,
	).withKey("e2e-redeliver-key").checking(redeliveredBody))
	sinkStep(t, env, sinkCase(
		"the same redeliver with the same key answers the same",
		http.MethodPost,
		deliveriesBase+"/"+delivered+"/redeliver",
		http.StatusOK,
	).withKey("e2e-redeliver-key").checking(redeliveredBody))
	sinkStep(t, env, sinkCase("the delivery is pending again", http.MethodGet, history, http.StatusOK).
		checking(func(body string) error {
			states, err := deliveryStates(body)
			if err != nil || states[delivered] != "pending" || states[pending] != "pending" ||
				states[stoppedNow] != "delivered" {
				return fmt.Errorf("%w: states %v: %w", errSinkAnswer, states, err)
			}

			return nil
		}))

	return delivered
}

// subscriptionAuditStep proves that the audit log holds the actions of the
// subscription steps, with the IDs of their objects. An empty delivery means
// that the redeliver steps did not run, so it checks no redeliver entry.
func subscriptionAuditStep(t *testing.T, env *e2e.Env, sub, delivery string) {
	t.Helper()

	status, body, err := env.APIStatus(t.Context(), http.MethodGet,
		"/api/audit/entries?organization="+e2e.Namespace, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list audit entries = %d, %v (%s)", status, err, body)
	}

	actions := []string{"subscription:create", "subscription:update"}
	ids := []string{sub}

	if delivery != "" {
		actions = append(actions, "delivery:redeliver")
		ids = append(ids, delivery)
	}

	for _, action := range actions {
		if !strings.Contains(body, `"action":"`+action+`"`) {
			t.Errorf("audit log holds no entry with the action %s", action)
		}
	}

	for _, id := range ids {
		if !strings.Contains(body, id) {
			t.Errorf("audit log holds no entry for %s", id)
		}
	}
}
