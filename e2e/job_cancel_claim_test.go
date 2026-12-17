//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/client"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

func TestCancelClaimedJob(t *testing.T) {
	t.Parallel()
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			cancelClaimedJob(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

func cancelClaimedJob(t *testing.T, env *e2e.Env) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), loopLimit)
	defer cancel()

	pool := makeLoopPool(t, env)
	rec := newLoopRecorder(t, env)
	rn := joinLoopRunner(t, env, rec, pool)
	rec.runnerID = rn.id
	token := cancelDeveloper(ctx, t, env)
	id := startLoopJob(t, env)
	work, stopped := holdCancelClaim(ctx, t, env, rn, rec)
	if work.Job != id {
		t.Fatal("the poll did not claim the plan job")
	}

	path := jobPath(e2e.Namespace, id)
	check := func(method, suffix, body, state string) {
		t.Helper()
		env.APIStep(ctx, t, token, e2e.APIStepSpec{
			UserAgent: jobActionsAgent, Name: "check the " + state + " job", Method: method,
			Path: path + suffix, Body: body, Want: http.StatusOK, Scheme: "token",
			Check: claimedJobState(id, state),
		})
	}
	check(http.MethodGet, "", "", "running")
	if env.InProcess() && liveCancelRequested(t, env, rn.id, work) {
		t.Fatal("the operation already has a cancel request")
	}
	check(http.MethodPost, "/cancel", `{"reason":"wrong branch"}`, "canceling")
	check(http.MethodGet, "", "", "canceling")
	if env.InProcess() && !liveCancelRequested(t, env, rn.id, work) {
		t.Fatal("the operation has no cancel request")
	}

	if cause := <-stopped; !errors.Is(cause, client.ErrCanceled) {
		t.Fatal("the runner did not receive the cancel request")
	}
	releaseCanceledClaim(ctx, t, rn, rec, work.Operation)
	check(http.MethodGet, "", "", "canceled")
	op := env.JobOperation(ctx, t, work.Operation)
	var empty durable.Claim
	if op.State != durable.StateCanceled || op.Claim != empty {
		t.Fatal("the canceled operation must have no claim")
	}
}

func claimedJobState(id, state string) func(string) error {
	return func(body string) error {
		var doc jobDoc
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			return fmt.Errorf("decode the job: %w", err)
		}
		if doc.ID != id || doc.State != state {
			return fmt.Errorf("%w: want the plan job in state %s", errJobDoc, state)
		}
		return nil
	}
}

func cancelDeveloper(ctx context.Context, t *testing.T, env *e2e.Env) string {
	t.Helper()
	var person e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/principals",
		body: `{"subject":"` + e2e.SignInSubject("cancel-developer") + `","kind":"person"}`, want: http.StatusCreated,
	}, &person)
	var role e2eRole
	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/roles",
		body: `{"name":"cancel-developer","actions":["namespace:read","unit:read","job:read","job:cancel"]}`,
		want: http.StatusCreated,
	}, &role)
	principalCall(ctx, t, env, principalStep{
		method: http.MethodPost, path: "/api/server/namespaces/" + e2e.Namespace + "/grants",
		body: `{"subject":"principal:` + person.ID + `","role":"` + role.ID + `"}`, want: http.StatusCreated,
	}, nil)
	return env.PersonalToken(ctx, t, person.ID, "cancel-developer").Secret
}

// The runner holds the claim before it opens a launcher session. Only a
// cancel from the server can give the work the cause client.ErrCanceled.
func holdCancelClaim(
	ctx context.Context,
	t *testing.T,
	env *e2e.Env,
	rn loopRunner,
	rec *loopRecorder,
) (protocol.Work, <-chan error) {
	t.Helper()
	loop, err := client.New(client.Config{
		Server: env.URL, Transport: rec, RunnerID: rn.id, Key: rn.key,
		Release: loopRelease, Lease: rn.lease, Wait: loopPollWait,
		Ticker: loopTicker, Now: nil, Random: nil, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal("create the runner loop")
	}
	run, stop := context.WithCancel(ctx)
	claimed := make(chan protocol.Work, 1)
	stopped := make(chan error, 1)
	done := make(chan struct{})
	t.Cleanup(func() { stop(); <-done })
	go func() {
		defer close(done)
		var cause error
		err := loop.Run(run, func(workCtx context.Context, w protocol.Work) error {
			claimed <- w
			<-workCtx.Done()
			cause = context.Cause(workCtx)
			stop()
			return nil
		})
		if err != nil {
			cause = err
		}
		stopped <- cause
	}()
	select {
	case w := <-claimed:
		if w.Operation == "" || w.Token <= 0 || w.ExpiresAt.IsZero() {
			t.Fatal("the poll returned an incomplete claim")
		}
		return w, stopped
	case <-done:
		t.Fatal("the runner stopped before it claimed the job")
	case <-ctx.Done():
		t.Fatal("no claim before the deadline")
	}
	var empty protocol.Work
	return empty, nil
}

// Read the live claim only in process. A store read stops a binary server.
func liveCancelRequested(t *testing.T, env *e2e.Env, owner string, w protocol.Work) bool {
	t.Helper()

	op := env.JobOperation(t.Context(), t, w.Operation)
	if op.State != durable.StateRunning || op.Claim.Owner != owner ||
		op.Claim.Token != w.Token || !op.Claim.ExpiresAt.After(op.UpdatedAt) {
		t.Fatal("the runner does not hold the live claim")
	}
	// A renewal can extend the lease that the poll returned.
	if op.Claim.ExpiresAt.Before(w.ExpiresAt) {
		t.Fatal("the stored claim expires before the lease from the poll")
	}
	return op.CancelRequested
}

// The runner can release a claim before the launcher opens a session.
func releaseCanceledClaim(
	ctx context.Context,
	t *testing.T,
	rn loopRunner,
	rec *loopRecorder,
	operation string,
) {
	t.Helper()
	c := session.Client{Server: rec.inner.base, Transport: rec.inner, Release: loopRelease, Now: nil, StepUser: nil}
	resp, err := c.Signed(ctx, rn.key, rn.id, &session.Request{
		Method: http.MethodPost, Path: strings.Replace(protocol.PathClaimRelease, "{operation}", operation, 1),
		Body: []byte(`{"reason":"canceled"}`), Header: nil,
	}, nil)
	if err != nil {
		t.Fatal("send the claim release")
	}
	if resp.Status != http.StatusNoContent {
		t.Fatalf("release = %d, want 204", resp.Status)
	}
}
