//go:build e2e

package e2e_test

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/notify/webhook"
)

// The IDs of the two tokens of the test.
const (
	soonID  = "tok-e2e-soon"
	laterID = "tok-e2e-later"
	day     = 24 * time.Hour
)

// TestServiceTokenNotice makes a token of a service principal that expires in
// 5 days, and proves that the webhook of its namespace gets one signed warning
// for it, and none for a token that expires later.
func TestServiceTokenNotice(t *testing.T) {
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

			recv := &signedReceiver{
				mu: sync.Mutex{}, key: nil, bodies: nil, raw: nil, bad: nil, signatures: nil,
				arrived: make(chan struct{}, maxNotices),
			}
			srv := httptest.NewTLSServer(recv)
			t.Cleanup(srv.Close)

			roots := x509.NewCertPool()
			roots.AddCert(srv.Certificate())
			sender := webhook.NewLoopback(srv.Listener.Addr().String(), roots, "example.com")
			t.Cleanup(sender.Close)

			env := e2e.NewEnvWithSinkSenders(t.Context(), t, e2e.NoCLI(), store, sender)
			serviceTokenScenario(t, env, recv)
		})
	}
}

func serviceTokenScenario(t *testing.T, env *e2e.Env, recv *signedReceiver) {
	t.Helper()

	ctx := t.Context()
	admin := env.SeedMember(ctx, t, e2e.Namespace, "admin")

	var (
		sink sinkDoc
		key  string
	)

	sinkStepAs(t, env, admin, sinkCase("make the token webhook", http.MethodPost, sinksBase, http.StatusCreated).
		withBody(`{"kind":"webhook","name":"Tokens","target":"https://hooks.example.com/tokens"}`).
		checking(func(answer string) error { return rememberSink(answer, &sink, &key) }))

	recv.mu.Lock()
	recv.key = []byte(key)
	recv.mu.Unlock()

	sinkStepAs(t, env, admin, sinkCase("subscribe to the token warnings", http.MethodPost,
		"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/subscriptions", http.StatusCreated).
		withBody(`{"sink":"`+sink.ID+`","filter":{"types":["service-token.*"]}}`))

	var bot e2ePrincipal

	principalCallWithToken(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/principals", `{"subject":"ci-warned"}`,
		http.StatusCreated,
	}, &bot)

	env.SeedServiceToken(ctx, t, e2e.ServiceToken{ID: laterID, PrincipalID: bot.ID, Name: "later", Left: 30 * day})
	digest := env.SeedServiceToken(
		ctx,
		t,
		e2e.ServiceToken{ID: soonID, PrincipalID: bot.ID, Name: "soon", Left: 5 * day},
	)

	env.StartTokenWarnings(ctx, t, "e2e-first")

	got := recv.waitForAttribute(t, "service-token.expiry-warning", "token.id", soonID)
	if got.Scope != e2e.Namespace || got.Object != e2e.Namespace || got.Attributes["level"] != "soon" ||
		got.Attributes["principal.id"] != bot.ID || got.Attributes["token.name"] != "soon" {
		t.Fatalf("warning = %+v, want the level soon of the token of %s", got, bot.Subject)
	}

	recv.mu.Lock()
	defer recv.mu.Unlock()

	if all := strings.Join(recv.raw, "\n"); len(recv.raw) != 1 || strings.Contains(all, digest) ||
		strings.Contains(all, laterID) {
		t.Fatalf(
			"the receiver got %d requests, want one, for the token that expires soon and with no digest",
			len(recv.raw),
		)
	}
}
