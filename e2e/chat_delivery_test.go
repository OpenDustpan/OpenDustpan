//go:build e2e

package e2e_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/notify/chat"
	"opendustpan.org/opendustpan/pkg/notify/chat/slack"
)

const chatDeliveryMarker = "e2e-chat-delivery-9921"

// chatDeliveryWait is how long a step waits for the dispatcher. The dispatcher
// polls every 5 seconds.
const chatDeliveryWait = 60 * time.Second

// chatDeliveryReceiver answers every request with the status and the text that
// the test set last.
type chatDeliveryReceiver struct {
	mu     sync.Mutex
	status int
	answer string
}

func (r *chatDeliveryReceiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if _, err := io.Copy(io.Discard, req.Body); err != nil {
		w.WriteHeader(http.StatusBadRequest)

		return
	}

	r.mu.Lock()
	status, answer := r.status, r.answer
	r.mu.Unlock()

	w.WriteHeader(status)

	if _, err := io.WriteString(w, answer); err != nil {
		return
	}
}

func (r *chatDeliveryReceiver) set(status int, answer string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.status, r.answer = status, answer
}

// TestChatDeliveryE2E proves the dispatcher path.
func TestChatDeliveryE2E(t *testing.T) {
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

			recv := &chatDeliveryReceiver{mu: sync.Mutex{}, status: http.StatusOK, answer: "ok"}
			srv := httptest.NewTLSServer(recv)
			t.Cleanup(srv.Close)

			roots := x509.NewCertPool()
			roots.AddCert(srv.Certificate())
			sender := chat.NewLoopback(srv.Listener.Addr().String(), roots, "example.com", []chat.Renderer{slack.New()})
			t.Cleanup(sender.Close)

			env := e2e.NewEnvWithSinkSenders(t.Context(), t, e2e.NoCLI(), store, sender)
			chatDeliveryScenario(t, env, recv)
		})
	}
}

// chatDeliveryMember stores the person that writes the subscriptions of the
// scenario, gives it the admin role in the namespace of the sinks, and returns
// its token. The dispatcher reads the creator of a subscription by the stable
// ID of its principal record and checks its grants, so the creator is a stored
// person that holds the actions to read and to manage the notifications of the
// namespace. The bootstrap administrator has no principal record, so the create
// of a subscription by it is refused (the last step of the scenario).
func chatDeliveryMember(t *testing.T, env *e2e.Env) string {
	t.Helper()

	return env.SeedMember(t.Context(), t, e2e.Namespace, "admin")
}

func chatDeliveryScenario(t *testing.T, env *e2e.Env, recv *chatDeliveryReceiver) {
	t.Helper()

	member := chatDeliveryMember(t, env)

	url1 := "https://hooks.slack.com/services/T000/B000/" + chatDeliveryMarker
	body1 := `{"kind":"chat","platform":"slack","name":"Ops1","url":"` + url1 + `"}`
	var sink1 sinkDoc
	sinkStepAs(
		t,
		env,
		member,
		sinkCase("make first chat sink", http.MethodPost, sinksBase, http.StatusCreated).withBody(body1).
			checking(func(answer string) error { return rememberSink(answer, &sink1, nil) }),
	)

	url2 := "https://hooks.slack.com/services/T111/B111/" + chatDeliveryMarker
	body2 := `{"kind":"chat","platform":"slack","name":"Ops2","url":"` + url2 + `"}`
	var sink2 sinkDoc
	sinkStepAs(
		t,
		env,
		member,
		sinkCase("make second chat sink", http.MethodPost, sinksBase, http.StatusCreated).withBody(body2).
			checking(func(answer string) error { return rememberSink(answer, &sink2, nil) }),
	)

	subBase := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/subscriptions"
	var sub1, sub2 sinkSubDoc
	sinkStepAs(t, env, member, sinkCase("make first subscription", http.MethodPost, subBase, http.StatusCreated).
		withBody(`{"sink":"`+sink1.ID+`"}`).
		checking(func(answer string) error { return rememberSub(answer, &sub1) }))
	sinkStepAs(t, env, member, sinkCase("make second subscription", http.MethodPost, subBase, http.StatusCreated).
		withBody(`{"sink":"`+sink2.ID+`"}`).
		checking(func(answer string) error { return rememberSub(answer, &sub2) }))

	// Change the address of the second sink so that PutSink appends the notice.
	changeBody := fmt.Sprintf(`{"version":%d,"name":"Ops2","url":"https://hooks.slack.com/services/T222/B222/%s"}`,
		sink2.Version, chatDeliveryMarker)
	sinkStepAs(t, env, member, sinkCase("change second sink", http.MethodPut, sinksBase+"/"+sink2.ID, http.StatusOK).
		withBody(changeBody).checking(sinkNeverContains(chatDeliveryMarker)))

	// The change suspends the second subscription, so only the first
	// subscription gets the notice. Poll its deliveries until the dispatcher
	// sends it.
	path1 := subBase + "/" + sub1.ID + "/deliveries"
	awaitDelivery(t, env, path1, "delivered", func(d deliveryDoc) bool { return d.State == "delivered" })

	// Receiver 500 gives pending with attempts, nextAt and lastError temporary.
	recv.set(http.StatusInternalServerError, "fail")
	resumeSubscription(t, env, member, resumeTarget{subBase + "/" + sub2.ID, sink2.ID, 2})
	sinkStepAs(
		t,
		env,
		member,
		sinkCase("change second sink again", http.MethodPut, sinksBase+"/"+sink2.ID, http.StatusOK).
			withBody(fmt.Sprintf(`{"version":%d,"name":"Ops2b","url":"https://hooks.slack.com/services/T333/B333/%s"}`,
				sink2.Version+1, chatDeliveryMarker)),
	)
	awaitDelivery(t, env, path1, "pending after a 500", func(d deliveryDoc) bool {
		return d.State == "pending" && d.LastError == "temporary" && d.Attempts > 0 && d.NextAt != ""
	})

	// Receiver 400 gives abandoned with permanent.
	recv.set(http.StatusBadRequest, "bad")
	resumeSubscription(t, env, member, resumeTarget{subBase + "/" + sub2.ID, sink2.ID, 4})
	sinkStepAs(
		t,
		env,
		member,
		sinkCase("change second sink third", http.MethodPut, sinksBase+"/"+sink2.ID, http.StatusOK).
			withBody(fmt.Sprintf(`{"version":%d,"name":"Ops2c","url":"https://hooks.slack.com/services/T444/B444/%s"}`,
				sink2.Version+2, chatDeliveryMarker)),
	)
	abandoned := awaitDelivery(t, env, path1, "abandoned after a 400", func(d deliveryDoc) bool {
		return d.State == "abandoned" && d.LastError == "permanent"
	})

	// Redeliver gives delivered with the same notification ID.
	recv.set(http.StatusOK, "ok")
	redeliverPath := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/deliveries/" + abandoned.ID + "/redeliver"
	redeliver(t, env, redeliverPath)
	awaitDelivery(t, env, path1, "redelivered", func(d deliveryDoc) bool {
		return d.Notification == abandoned.Notification && d.State == "delivered"
	})

	// The bootstrap administrator has no principal record, so a subscription of
	// it could never be read by the dispatcher: the create is refused.
	sinkStep(t, env, sinkCase("the bootstrap administrator makes no subscription", http.MethodPost, subBase,
		http.StatusForbidden).withBody(`{"sink":"`+sink1.ID+`"}`))
}

// redeliver sends the stopped delivery at path again. The server refuses it
// until the wait of the first manual redelivery (30 seconds) has passed since
// the delivery stopped, so the step asks again until the server accepts.
func redeliver(t *testing.T, env *e2e.Env, path string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), chatDeliveryWait)
	defer cancel()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	last := 0

	for {
		status, body, err := env.APIStatus(ctx, http.MethodPost, path, "")
		if ctx.Err() == nil && err != nil {
			t.Fatalf("POST redeliver: %v", err)
		}

		if err == nil && status == http.StatusOK {
			checkRedelivery(t, body)

			return
		}

		if err == nil {
			last = status

			if strings.Contains(body, chatDeliveryMarker) {
				t.Fatalf("redeliver answer holds a secret: %s", body)
			}
		}

		select {
		case <-ctx.Done():
			t.Fatalf("redeliver was not accepted, last status %d", last)
		case <-ticker.C:
		}
	}
}

// checkRedelivery checks that the answer of a redelivery shows the host of the
// destination and no other part of its URL.
func checkRedelivery(t *testing.T, body string) {
	t.Helper()

	var got struct {
		State    string `json:"state"`
		SinkHost string `json:"sinkHost"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode the redelivery: %v", err)
	}

	if got.State != "pending" || got.SinkHost == "" || strings.Contains(body, chatDeliveryMarker) {
		t.Fatalf("answer of the redelivery = %s, want a pending delivery with a host and no secret", body)
	}
}

// resumeTarget names the subscription that resumeSubscription resumes: its
// path, its sink and the version that the step read.
type resumeTarget struct {
	path    string
	sink    string
	version int
}

// resumeSubscription makes the suspended subscription at path active again, so
// that the next change of its sink appends a notice again. A change of a sink
// suspends each active subscription of it.
func resumeSubscription(t *testing.T, env *e2e.Env, member string, sub resumeTarget) {
	t.Helper()

	path := sub.path
	body := fmt.Sprintf(`{"version":%d,"sink":%q,"state":"active"}`, sub.version, sub.sink)
	sinkStepAs(t, env, member, sinkCase("resume the second subscription", http.MethodPut, path, http.StatusOK).
		withBody(body))
}

type sinkSubDoc struct {
	ID string `json:"id"`
}

func rememberSub(answer string, out *sinkSubDoc) error {
	var v sinkSubDoc
	if err := json.Unmarshal([]byte(answer), &v); err != nil {
		return fmt.Errorf("decode subscription: %w", err)
	}

	out.ID = v.ID

	return nil
}

type deliveryDoc struct {
	ID           string `json:"id"`
	Notification string `json:"notification"`
	State        string `json:"state"`
	Attempts     int    `json:"attempts"`
	NextAt       string `json:"nextAt"`
	LastError    string `json:"lastError"`
}

// getDeliveries reads the deliveries of one subscription and checks that the
// answer holds no URL and no secret.
func getDeliveries(ctx context.Context, t *testing.T, env *e2e.Env, path string) []deliveryDoc {
	t.Helper()

	status, body, err := env.APIStatus(ctx, http.MethodGet, path, "")
	if ctx.Err() != nil {
		return nil
	}

	if err != nil || status != http.StatusOK {
		t.Fatalf("GET deliveries = %d, %v (%s)", status, err, body)
	}

	if strings.Contains(body, chatDeliveryMarker) || strings.Contains(body, "/services/") {
		t.Fatalf("deliveries answer holds a URL or secret: %s", body)
	}

	var v struct {
		Deliveries []deliveryDoc `json:"deliveries"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("decode deliveries: %v", err)
	}

	return v.Deliveries
}

// awaitDelivery polls the deliveries at path until one matches, and returns it.
func awaitDelivery(
	t *testing.T, env *e2e.Env, path, what string, match func(deliveryDoc) bool,
) deliveryDoc {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), chatDeliveryWait)
	defer cancel()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		for _, d := range getDeliveries(ctx, t, env, path) {
			if match(d) {
				return d
			}
		}

		select {
		case <-ctx.Done():
			t.Fatalf("no delivery: %s", what)
		case <-ticker.C:
		}
	}
}
