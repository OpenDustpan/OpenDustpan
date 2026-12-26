//go:build e2e

package e2e_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/notify/chat"
	"opendustpan.org/opendustpan/pkg/notify/chat/slack"
)

// heldLockWorkspace is the workspace that the long-held lock scenario locks.
const heldLockWorkspace = "lock-watch"

// heldLockCollection is the collection of that workspace. The scenario puts a
// manual lock on it.
const heldLockCollection = "held-set"

// heldLockWait is how long the scenario waits for the notification. The limit
// is 1 minute and the check runs once each minute, so the notification comes
// within 2 minutes of the lock. The dispatcher adds up to 5 seconds.
const heldLockWait = 4 * time.Minute

// heldLockSettings is the settings path of the e2e namespace.
const heldLockSettings = "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/settings"

// heldLockReceiver keeps the body of each chat message that the server sends.
type heldLockReceiver struct {
	bodies []string
	mu     sync.Mutex
}

func (r *heldLockReceiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)

		return
	}

	r.mu.Lock()
	r.bodies = append(r.bodies, string(body))
	r.mu.Unlock()

	w.WriteHeader(http.StatusOK)

	if _, err := io.WriteString(w, "ok"); err != nil {
		return
	}
}

// matching returns the bodies that hold each part.
func (r *heldLockReceiver) matching(parts ...string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var out []string

	for _, b := range r.bodies {
		ok := true

		for _, p := range parts {
			ok = ok && strings.Contains(b, p)
		}

		if ok {
			out = append(out, b)
		}
	}

	return out
}

// TestLongHeldLocksE2E proves the page "Get a notification when a lock is held
// too long" on each store: the namespace setting shows its default, a value
// outside the bounds is refused, a lower limit is stored, and an OpenTofu lock
// held past the limit gives one notification at the chat destination of a
// subscription whose filter names the type. A manual lock on the collection of
// the workspace gives its own notification, which names the collection. Later
// checks add no second one.
func TestLongHeldLocksE2E(t *testing.T) {
	t.Parallel()

	if !e2e.SinkSendersApply() {
		t.Skip("the seam of the receiver is in the in-process server only")
	}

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

			recv := &heldLockReceiver{bodies: nil, mu: sync.Mutex{}}
			srv := httptest.NewTLSServer(recv)
			t.Cleanup(srv.Close)

			roots := x509.NewCertPool()
			roots.AddCert(srv.Certificate())
			sender := chat.NewLoopback(srv.Listener.Addr().String(), roots, "example.com", []chat.Renderer{slack.New()})
			t.Cleanup(sender.Close)

			env := e2e.NewEnvWithSinkSenders(t.Context(), t, e2e.NoCLI(), store, sender)
			longHeldLockScenario(t, env, recv)
		})
	}
}

func longHeldLockScenario(t *testing.T, env *e2e.Env, recv *heldLockReceiver) {
	t.Helper()

	ctx := t.Context()
	member := chatDeliveryMember(t, env)

	// The destination and a subscription for the one type, as the page shows.
	var sink sinkDoc
	sinkStepAs(t, env, member, sinkCase("make the chat destination", http.MethodPost, sinksBase, http.StatusCreated).
		withBody(`{"kind":"chat","platform":"slack","name":"Locks",`+
			`"url":"https://hooks.slack.com/services/T000/B000/lock-watch"}`).
		checking(func(answer string) error { return rememberSink(answer, &sink, nil) }))

	subBase := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/subscriptions"
	var sub sinkSubDoc
	sinkStepAs(t, env, member, sinkCase("subscribe to lock.held-too-long", http.MethodPost, subBase,
		http.StatusCreated).withBody(`{"sink":"`+sink.ID+`","filter":{"types":["lock.held-too-long"]}}`).
		checking(func(answer string) error { return rememberSub(answer, &sub) }))

	heldLockSettingSteps(ctx, t, env)

	// The lock of OpenTofu on a new workspace, as `tofu plan` takes it.
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: "", Name: "create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + heldLockWorkspace + `"}}}`,
		Want: http.StatusCreated, Check: nil, Scheme: "",
	})

	wsID := env.WorkspaceIDByName(ctx, t, heldLockWorkspace)

	status, body, err := env.TFEStatusA(ctx, http.MethodPost, "/api/v2/workspaces/"+wsID+"/actions/lock",
		`{"data":{"attributes":{"reason":"plan"}}}`)
	if err != nil || status != http.StatusOK {
		t.Fatalf("lock the workspace = %d, %v (%s)", status, err, body)
	}

	unit := "opentofu:" + e2e.Namespace + "/" + heldLockWorkspace
	lockHeldCollection(t, env, unit)

	// The server reports the age that it measured, and the age is more than
	// the limit; the unit tests of the check prove the bound on an injected
	// clock.
	got := awaitHeldLockMessage(ctx, t, recv, unit)

	for _, part := range []string{e2e.Subject, "1m0s"} {
		if !strings.Contains(got, part) {
			t.Fatalf("the message does not name %q: %s", part, got)
		}
	}

	held := e2e.Namespace + "/" + heldLockCollection
	if got := awaitHeldLockMessage(ctx, t, recv, held); !strings.Contains(got, e2e.Subject) {
		t.Fatalf("the message does not name the holder of the collection lock: %s", got)
	}

	// Two more checks add no second notification for the same lock.
	wait := time.NewTimer(2*time.Minute + 10*time.Second)
	defer wait.Stop()

	select {
	case <-ctx.Done():
		t.Fatalf("the test ended before the later checks: %v", ctx.Err())
	case <-wait.C:
	}

	for _, object := range []string{unit, held} {
		if n := len(recv.matching(object)); n != 1 {
			t.Fatalf("messages for %s = %d, want 1", object, n)
		}
	}

	status, body, err = env.TFEStatusA(ctx, http.MethodPost, "/api/v2/workspaces/"+wsID+"/actions/unlock", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("unlock the workspace = %d, %v (%s)", status, err, body)
	}
}

// lockHeldCollection puts unit into a new collection and takes a manual lock on
// the collection.
func lockHeldCollection(t *testing.T, env *e2e.Env, unit string) {
	t.Helper()

	for _, c := range []collectionCall{
		{
			name: "make the collection of the held lock", method: http.MethodPost, path: collectionsBase,
			body: collectionBody(t, heldLockCollection), want: http.StatusCreated, check: nil,
		},
		{
			name: "move the workspace of the held lock into the collection", method: http.MethodPut,
			path: "/api/inventory/unit-collection?unit=" + url.QueryEscape(unit),
			body: moveBody(t, heldLockCollection), want: http.StatusOK, check: nil,
		},
		{
			name: "lock the collection past the limit", method: http.MethodPut,
			path: collectionsBase + "/" + heldLockCollection + "/lock",
			body: lockBody(lockReasonText), want: http.StatusOK, check: nil,
		},
	} {
		lockCall(t, env, actorA, c)
	}
}

// heldLockSettingSteps proves the setting steps of the page: the default with
// its source, refused values, and a change to 1 minute.
func heldLockSettingSteps(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	read, doc := settingsRead(ctx, t, env, heldLockSettings)

	item := settingFor(t, doc, "lock.heldTooLongLimit")
	if item.Value != "1h0m0s" || item.Source != "default" || item.Apply != "live" {
		t.Fatalf("lock.heldTooLongLimit = %+v, want 1h0m0s from the default", item)
	}

	tag := read.Header.Get("ETag")

	for _, bad := range []string{`"30s"`, `"721h"`, `"one hour"`, `60`} {
		settingsWant(ctx, t, env, settingsReq{
			path: heldLockSettings, ifMatch: tag,
			body: `{"lock.heldTooLongLimit":` + bad + `}`,
		},
			settingsAnswer{status: http.StatusBadRequest, code: "settings.value-invalid"})
	}

	changed := settingsWant(ctx, t, env, settingsReq{
		path: heldLockSettings, ifMatch: tag,
		body: `{"lock.heldTooLongLimit":"1m"}`,
	}, settingsAnswer{status: http.StatusOK, code: ""})

	item = settingFor(t, changed, "lock.heldTooLongLimit")
	if (item.Value != "1m0s" && item.Value != "1m") || item.Source != "database" {
		t.Fatalf("lock.heldTooLongLimit after the change = %+v, want 1m from the database", item)
	}
}

// awaitHeldLockMessage waits for the chat message of the lock on unit and
// returns it.
func awaitHeldLockMessage(ctx context.Context, t *testing.T, recv *heldLockReceiver, unit string) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, heldLockWait)
	defer cancel()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		if got := recv.matching(unit); len(got) > 0 {
			var doc map[string]any
			if err := json.Unmarshal([]byte(got[0]), &doc); err != nil {
				t.Fatalf("the chat message is not JSON: %v (%s)", err, got[0])
			}

			return got[0]
		}

		select {
		case <-ctx.Done():
			t.Fatalf("no lock.held-too-long message for %s within %s", unit, heldLockWait)
		case <-ticker.C:
		}
	}
}
