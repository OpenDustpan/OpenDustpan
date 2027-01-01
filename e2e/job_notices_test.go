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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/webhook"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// leakMarker stands for a secret in the text of a failed job. No webhook
// body may hold it.
const leakMarker = "e2e-job-notice-marker"

// maxNotices is more than the number of requests that one test gets, so the
// receiver never waits for the test.
const maxNotices = 100

// signedReceiver is a webhook receiver of a user: it checks the signature of
// each request with its key, and keeps the bodies that pass.
type signedReceiver struct {
	mu     sync.Mutex
	key    []byte
	bodies []jobNoticeDoc
	raw    []string
	bad    []string
	// signatures is the number of signatures of each accepted request.
	signatures []int
	// arrived gets one value for each request, so that a test waits for the
	// next one.
	arrived chan struct{}
}

// jobNoticeDoc is the part of a webhook body that the test reads.
type jobNoticeDoc struct {
	ID         string            `json:"id"`
	Type       string            `json:"type"`
	Scope      string            `json:"scope"`
	Object     string            `json:"object"`
	Attributes map[string]string `json:"attributes"`
	Sequence   int64             `json:"sequence"`
}

func (r *signedReceiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)

		return
	}

	defer func() { r.arrived <- struct{}{} }()

	r.mu.Lock()
	defer r.mu.Unlock()

	h := notify.Headers{
		NotificationID: req.Header.Get(notify.HeaderNotificationID),
		Timestamp:      req.Header.Get(notify.HeaderTimestamp),
		Signature:      req.Header.Get(notify.HeaderSignature),
	}

	var doc jobNoticeDoc

	// The receiver checks the signature at the time that the server signed. The
	// tests of the package notify check the age of a request.
	signedAt, err := strconv.ParseInt(h.Timestamp, 10, 64)
	if err == nil {
		err = notify.Verify([][]byte{r.key}, h, body, time.Unix(signedAt, 0))
	}

	if err == nil {
		err = json.Unmarshal(body, &doc)
	}

	if err != nil || doc.ID != h.NotificationID {
		r.bad = append(r.bad, fmt.Sprintf("%v: %s", err, body))
		w.WriteHeader(http.StatusForbidden)

		return
	}

	r.bodies = append(r.bodies, doc)
	r.raw = append(r.raw, string(body))
	r.signatures = append(r.signatures, strings.Count(h.Signature, "v1="))
}

// waitFor returns the first verified body of the type kind for the job id.
func (r *signedReceiver) waitFor(t *testing.T, id, kind string) jobNoticeDoc {
	t.Helper()

	return r.waitForAttribute(t, kind, "job.id", id)
}

// waitForAttribute returns the first verified body of the type kind whose
// attribute key has the value want.
func (r *signedReceiver) waitForAttribute(t *testing.T, kind, key, want string) jobNoticeDoc {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), chatDeliveryWait)
	defer cancel()

	for {
		r.mu.Lock()
		bad, bodies := strings.Join(r.bad, "\n"), append([]jobNoticeDoc(nil), r.bodies...)
		r.mu.Unlock()

		if bad != "" {
			t.Fatalf("the receiver refused a request: %s", bad)
		}

		for i := range bodies {
			if bodies[i].Type == kind && bodies[i].Attributes[key] == want {
				return bodies[i]
			}
		}

		select {
		case <-r.arrived:
		case <-ctx.Done():
			t.Fatalf("no signed %s with %s %s arrived", kind, key, want)
		}
	}
}

// TestJobNotices follows the jobs of a workspace through the API and a runner,
// and proves that a receiver with the signing key gets one signed notification
// for each state that a person acts on.
func TestJobNotices(t *testing.T) {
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
				mu:     sync.Mutex{},
				key:    nil,
				bodies: nil,
				raw:    nil,
				bad:    nil, signatures: nil,
				arrived: make(chan struct{}, maxNotices),
			}
			srv := httptest.NewTLSServer(recv)
			t.Cleanup(srv.Close)

			roots := x509.NewCertPool()
			roots.AddCert(srv.Certificate())
			sender := webhook.NewLoopback(srv.Listener.Addr().String(), roots, "example.com")
			t.Cleanup(sender.Close)

			jobNoticesScenario(t, e2e.NewEnvWithSinkSenders(t.Context(), t, e2e.NoCLI(), store, sender), recv)
		})
	}
}

func jobNoticesScenario(t *testing.T, env *e2e.Env, recv *signedReceiver) {
	t.Helper()

	ctx := t.Context()
	member := env.SeedMember(ctx, t, e2e.Namespace, "admin")

	var (
		sink sinkDoc
		key  string
	)

	sinkStepAs(t, env, member, sinkCase("make the job webhook", http.MethodPost, sinksBase, http.StatusCreated).
		withBody(`{"kind":"webhook","name":"Runs","target":"https://hooks.example.com/runs"}`).
		checking(func(answer string) error { return rememberSink(answer, &sink, &key) }))

	recv.mu.Lock()
	recv.key = []byte(key)
	recv.mu.Unlock()

	sinkStepAs(t, env, member, sinkCase("subscribe to the jobs", http.MethodPost,
		"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/subscriptions", http.StatusCreated).
		withBody(`{"sink":"`+sink.ID+`","filter":{"types":["job.*"],"tools":["opentofu"]}}`))

	pool := makeLoopPool(t, env)
	runner := env.JoinFakeRunner(ctx, t, e2e.Namespace, pool, "builder")

	passed := runLoopJob(
		t,
		env,
		runner,
		protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil},
	)
	started := recv.waitFor(t, passed, "job.started")

	if started.Scope != e2e.Namespace || started.Object != "opentofu:"+e2e.Namespace+"/"+loopUnit ||
		started.Attributes["job.operation"] != "plan" {
		t.Fatalf("job.started = %+v, want the plan job of %s", started, loopUnit)
	}

	if ended := recv.waitFor(t, passed, "job.succeeded"); ended.Sequence <= started.Sequence {
		t.Fatalf("job.succeeded has the sequence %d, want more than %d", ended.Sequence, started.Sequence)
	}

	failed := runLoopJob(
		t,
		env,
		runner,
		protocol.Finish{
			Succeeded:     false,
			Message:       "exit 1: " + leakMarker,
			ResourcesLeft: nil,
			LeaseLost:     false,
			UnstoredState: nil,
		},
	)
	recv.waitFor(t, failed, "job.failed")
	// The server does not order its sends, so job.started can arrive after job.failed.
	// It has only the signature of the first key, and the receiver gives that key up next.
	recv.waitFor(t, failed, "job.started")

	rotateTheSigningKey(t, env, member, recv, sink.ID)

	recv.mu.Lock()
	defer recv.mu.Unlock()

	if all := strings.Join(recv.raw, "\n"); strings.Contains(all, leakMarker) ||
		strings.Contains(all, "wrong branch") {
		t.Fatalf("a webhook body holds the reason of a job: %s", all)
	}
}

// rotateTheSigningKey adds a second signing key, moves the receiver to it and
// deletes the first key. The receiver knows only the new key, and it gets a
// notification that it can check before and after the delete.
func rotateTheSigningKey(t *testing.T, env *e2e.Env, member string, recv *signedReceiver, sinkID string) {
	t.Helper()

	var before, added sinkKeysDoc

	path := sinksBase + "/" + sinkID

	sinkStepAs(t, env, member, sinkCase("read the signing keys of the webhook", http.MethodGet, path, http.StatusOK).
		checking(func(answer string) error { return json.Unmarshal([]byte(answer), &before) }))

	if len(before.SigningKeys) != 1 {
		t.Fatalf("the webhook lists %d signing keys, want 1", len(before.SigningKeys))
	}

	sinkStepAs(t, env, member, sinkCase("add a second signing key", http.MethodPost, path+"/signing-keys",
		http.StatusCreated).
		checking(func(answer string) error { return json.Unmarshal([]byte(answer), &added) }))

	recv.mu.Lock()
	recv.key = []byte(added.SigningKey)
	recv.mu.Unlock()

	recv.waitFor(t, cancelLoopJob(t, env), "job.canceled")

	sinkStepAs(t, env, member, sinkCase("delete the old signing key", http.MethodDelete,
		path+"/signing-keys/"+before.SigningKeys[0].ID, http.StatusNoContent))
	recv.waitFor(t, cancelLoopJob(t, env), "job.canceled")

	recv.mu.Lock()
	defer recv.mu.Unlock()

	if n := len(recv.signatures); n < 2 || recv.signatures[n-2] != 2 || recv.signatures[n-1] != 1 {
		t.Fatalf("signatures of each request = %v, want two during the rotation and one after it", recv.signatures)
	}
}

// sinkKeysDoc is the part of an answer that the rotation reads.
type sinkKeysDoc struct {
	ID          string        `json:"id"`
	SigningKey  string        `json:"signingKey"`
	SigningKeys []sinkKeysRef `json:"signingKeys"`
}

// sinkKeysRef is one signing key of a read.
type sinkKeysRef struct {
	ID string `json:"id"`
}

// cancelLoopJob starts a plan job and cancels it. It returns the ID of the job.
func cancelLoopJob(t *testing.T, env *e2e.Env) string {
	t.Helper()

	id := startLoopJob(t, env)
	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "cancel the job of the notice", Method: http.MethodPost,
		Path: jobPath(e2e.Namespace, id) + "/cancel", Body: `{"reason":"wrong branch"}`, Want: http.StatusOK,
		Scheme: "token", Check: claimedJobState(id, "canceled"),
	})

	return id
}

// runLoopJob starts a plan job, runs its steps as runner and ends it with end.
// It returns the ID of the job.
func runLoopJob(t *testing.T, env *e2e.Env, runner *e2e.FakeRunner, end protocol.Finish) string {
	t.Helper()

	ctx := t.Context()
	id := startLoopJob(t, env)

	work := runner.Poll(ctx, t, pollWait)
	if work == nil || work.Job != id {
		t.Fatalf("the poll gave %+v, want job %s", work, id)
	}

	handoff := runner.Handoff(ctx, t, work.Operation)
	launcher := env.OpenSession(ctx, t, handoff)

	if end.Succeeded {
		run := launched{env: env, job: id, handoff: handoff, launcher: launcher}
		for i := range launcher.Assignment.Steps {
			step := &launcher.Assignment.Steps[i]
			run.writesTheStep(ctx, t, step.Name, []byte("plan\n"))
		}

		run.storesThePlan(ctx, t)
	}

	wantNoContent(t, "end the plan", func() (int, []byte) {
		return launcher.Post(ctx, t, protocol.PathSessionFinish, end)
	})

	return id
}
