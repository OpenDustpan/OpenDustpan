package dustpan_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// people signs in each token as an administrator of the same name.
type people struct{}

func (people) AuthenticateToken(_ context.Context, credential string) (identity.Principal, error) {
	var p identity.Principal

	p.Subject, p.Admin = credential, true

	return p, nil
}

// budgetRoute is one request of alice that passes every check before its body.
type budgetRoute struct {
	routeCase

	auth string
}

// startedUpdate is an update with its lease token.
type startedUpdate struct {
	UpdateID string `json:"updateID"`
	Token    string `json:"token"`
}

// startUpdate starts an update of the stack at path as person, and returns it.
func startUpdate(t *testing.T, f fixture, path, person string) startedUpdate {
	t.Helper()

	var update startedUpdate

	status, body := f.do(t, http.MethodPost, path+"/update", person, `{}`)
	if err := json.Unmarshal([]byte(body), &update); status != http.StatusOK || err != nil {
		t.Fatalf("create the update = %d: %s", status, body)
	}

	status, body = f.do(t, http.MethodPost, path+"/update/"+update.UpdateID, person, `{}`)
	if err := json.Unmarshal([]byte(body), &update); status != http.StatusOK || err != nil || update.Token == "" {
		t.Fatalf("start the update = %d", status)
	}

	return update
}

// declareState declares a state version of the workspace acme/web as alice.
func declareState(t *testing.T, f fixture) (workspace.PendingState, string) {
	t.Helper()

	svc := f.srv.Workspaces()

	name, err := workspace.ParseName("web")
	if err != nil {
		t.Fatal(err)
	}

	ws, err := svc.Create(t.Context(), workspace.Ref{Namespace: "acme", Name: name}, placeWorkspace(t, f.store, "acme"))
	if err != nil {
		t.Fatal(err)
	}

	locked, err := svc.Lock(t.Context(), ws.ID, "alice", "apply")
	if err != nil {
		t.Fatal(err)
	}

	pending, err := svc.BeginState(t.Context(), ws.ID, "alice", workspace.NewState{
		Lineage: "l1", MD5: "d41d8cd98f00b204e9800998ecf8427e", Outputs: nil, Serial: 1, Force: false,
	}, workspace.Authority{Allow: namespace.Overrides{Forced: false, Unlocked: false}, Record: nil, HeldLockID: ""})
	if err != nil {
		t.Fatal(err)
	}

	return pending, locked.Lock.ID
}

// budgetRoutes returns each route of unauthenticatedCases with the credentials of
// alice, on a server with a body budget of budget bytes.
func budgetRoutes(t *testing.T, budget int64) (fixture, []budgetRoute) {
	t.Helper()

	f := newBudgetFixture(t, people{}, budget)
	f.createNamespace(t, "acme", installationName)

	status, body := f.do(
		t,
		http.MethodPost,
		"/api/stacks/acme/proj",
		"alice",
		`{"stackName":"stk"}`,
	)
	if status != http.StatusOK {
		t.Fatalf("create the stack = %d: %s", status, body)
	}

	update := startUpdate(t, f, "/api/stacks/acme/proj/stk", "alice")
	pending, lock := declareState(t, f)

	cases := unauthenticatedCases(
		pending.Version.Workspace.String(), pending.Version.ID.String(), pending.Upload.Reveal(),
	)
	routes := make([]budgetRoute, 0, len(cases))

	for _, c := range cases {
		r := budgetRoute{routeCase: c, auth: "token alice"}
		r.target = strings.Replace(r.target, "upd-test0001", update.UpdateID, 1)

		switch {
		case strings.Contains(r.target, "/update/"):
			r.auth = "update-token " + update.Token
		case strings.Contains(r.target, "-uploads/"):
			r.auth = ""
		case strings.HasPrefix(r.target, "/tofu/"):
			r.target += "?ID=" + lock
			r.auth = "Bearer alice"
		case strings.HasPrefix(r.target, "/api/v2/"):
			r.auth = "Bearer alice"
		default:
		}

		routes = append(routes, r)
	}

	return f, routes
}

// serve sends r with body to the handler of f.
func (r budgetRoute) serve(t *testing.T, f fixture, body io.Reader, encoding string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), r.method, r.target, body)
	req.Header.Set("Accept", "application/vnd.pulumi+8")
	req.Header.Set("Content-Encoding", encoding)

	if r.auth != "" {
		req.Header.Set("Authorization", r.auth)
	}

	if sized, ok := body.(interface{ Len() int }); ok {
		req.ContentLength = int64(sized.Len())
	}

	rec := httptest.NewRecorder()
	f.server.Config.Handler.ServeHTTP(rec, req)

	return rec
}

// stalledBody is a body whose read ends at the deadline.
type stalledBody struct{}

func (stalledBody) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }

// TestSlowBodyIsBusyOnEachRoute proves that each route with a reservation answers
// 503 for a body that stops, so that each CLI tries it again.
func TestSlowBodyIsBusyOnEachRoute(t *testing.T) {
	t.Parallel()

	f, routes := budgetRoutes(t, 0)

	for _, r := range routes {
		rec := r.serve(t, f, stalledBody{}, "")

		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" ||
			!strings.Contains(rec.Body.String(), bodygate.ErrSlow.Error()) {
			t.Errorf("%s: status %d: %s", r.name, rec.Code, rec.Body)
		}
	}
}

// blockedBody is a body that sends left spaces, tells that they arrived, and waits.
type blockedBody struct {
	left       int
	reads, end chan struct{}
}

func (b *blockedBody) Len() int { return b.left }

func (b *blockedBody) Read(p []byte) (int, error) {
	if b.left > 0 {
		n := copy(p[:min(len(p), b.left)], bytes.Repeat([]byte(" "), len(p)))
		b.left -= n

		return n, nil
	}

	select {
	case b.reads <- struct{}{}:
	case <-b.end:
	}

	<-b.end

	return 0, io.EOF
}

// TestPartOfOnePersonOnEachRoute proves that each route counts its body for the
// person who sends it, also when the credential is a lease or an upload URL.
func TestPartOfOnePersonOnEachRoute(t *testing.T) {
	t.Parallel()

	f, routes := budgetRoutes(t, 0)
	reads, end, done := make(chan struct{}), make(chan struct{}), make(chan struct{})

	full := budgetRoute{routeCase{"", http.MethodPost, "/api/stacks/acme/proj/stk/import"}, "token alice"}

	for range 2 {
		go func() {
			full.serve(t, f, &blockedBody{left: 32 << 20, reads: reads, end: end}, "")
			done <- struct{}{}
		}()

		// Two bodies of 32 MiB are the part of alice.
		select {
		case <-reads:
		case <-done:
			t.Fatal("the server did not read a body that fits")
		}
	}

	for _, r := range routes {
		rec := r.serve(t, f, strings.NewReader(`{}`), "")

		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" ||
			!strings.Contains(rec.Body.String(), bodygate.ErrOwnerFull.Error()) {
			t.Errorf("%s: status %d: %s", r.name, rec.Code, rec.Body)
		}
	}

	other := budgetRoute{routeCase{"", http.MethodPost, "/api/stacks/acme/proj/stk/batch-encrypt"}, "token bob"}
	if rec := other.serve(t, f, strings.NewReader(`{"plaintexts":["YQ=="]}`), ""); rec.Code != http.StatusOK {
		t.Errorf("another person: status %d: %s", rec.Code, rec.Body)
	}

	close(end)
	<-done
	<-done
}

// crowdedBody is a body of left spaces in chunks of 512 bytes. Another request takes the budget at its start.
type crowdedBody struct {
	left  int
	crowd func()
}

func (b *crowdedBody) Len() int { return b.left }

func (b *crowdedBody) Read(p []byte) (int, error) {
	if b.crowd != nil {
		b.crowd()
		b.crowd = nil
	}

	if b.left == 0 {
		return 0, io.EOF
	}

	n := copy(p[:min(len(p), b.left, 512)], bytes.Repeat([]byte(" "), len(p)))
	b.left -= n

	return n, nil
}

// TestBudgetFullInTheMiddleOnEachRoute proves that a body that finds no room in its
// middle gets 503, after the server read its rest. Else the client can get a reset
// connection and no answer.
func TestBudgetFullInTheMiddleOnEachRoute(t *testing.T) {
	t.Parallel()

	const budget = 1 << 20

	f, routes := budgetRoutes(t, budget)
	other := budgetRoute{routeCase{"", http.MethodPost, "/api/stacks/acme/proj/stk/batch-encrypt"}, "token bob"}

	for _, r := range routes {
		reads, end, done := make(chan struct{}), make(chan struct{}), make(chan struct{})

		body := &crowdedBody{left: 4096, crowd: func() {
			go func() {
				defer close(done)

				other.serve(t, f, &blockedBody{left: budget - 100, reads: reads, end: end}, "")
			}()

			select {
			case <-reads:
			case <-done:
				t.Errorf("%s: the body of the other person ended", r.name)
			}
		}}

		rec := r.serve(t, f, body, "")
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" ||
			!strings.Contains(rec.Body.String(), bodygate.ErrFull.Error()) || body.left != 0 {
			t.Errorf("%s: status %d, %d bytes not read: %s", r.name, rec.Code, body.left, rec.Body)
		}

		close(end)
		<-done
	}
}

// TestCompressedBodyIsChargedOnEachRoute proves that a small compressed body
// cannot take more memory than the budget.
func TestCompressedBodyIsChargedOnEachRoute(t *testing.T) {
	t.Parallel()

	const budget = 1 << 20

	var body bytes.Buffer

	gz := gzip.NewWriter(&body)
	if _, err := io.WriteString(gz, `{"x":"`+strings.Repeat(" ", 2*budget)+`"}`); err != nil {
		t.Fatal(err)
	}

	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	f, routes := budgetRoutes(t, budget)
	checked := 0

	for _, r := range routes {
		// These routes take no compressed body. The report and the path have a limit
		// of 8 KiB.
		if !strings.HasPrefix(r.target, "/api/stacks/") || strings.Contains(r.target, "/log-") ||
			strings.HasSuffix(r.target, "/reveal") {
			continue
		}

		checked++

		rec := r.serve(t, f, bytes.NewReader(body.Bytes()), "gzip")

		if rec.Code != http.StatusRequestEntityTooLarge ||
			!strings.Contains(rec.Body.String(), "max-body-bytes-in-flight") {
			t.Errorf("%s: status %d: %s", r.name, rec.Code, rec.Body)
		}
	}

	if checked != 10 {
		t.Errorf("checked %d routes, want 10", checked)
	}
}

// TestWrongLeaseReadsNoBody proves that a caller with a wrong lease token cannot
// use the budget.
func TestWrongLeaseReadsNoBody(t *testing.T) {
	t.Parallel()

	f, routes := budgetRoutes(t, 0)
	_, others := budgetRoutes(t, 0)
	checked := 0

	for i, r := range routes {
		if !strings.HasPrefix(r.auth, "update-token ") {
			continue
		}

		checked++

		r.auth = others[i].auth
		body := newTracker()
		rec := r.serve(t, f, body, "")

		if rec.Code < 400 || rec.Code >= 500 || body.read.Load() {
			t.Errorf("%s: status %d, body read: %v: %s", r.name, rec.Code, body.read.Load(), rec.Body)
		}
	}

	if checked != 5 {
		t.Errorf("checked %d routes, want 5", checked)
	}
}
