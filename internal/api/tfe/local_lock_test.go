package tfe_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const localReason = "local-without-wrapper"

func localRequest(t *testing.T, h http.Handler, pathID, token string, want int) string {
	t.Helper()
	method, path := http.MethodGet, "/api/v2/workspaces/"+pathID
	body := ""
	if strings.Contains(pathID, "/actions/") {
		method = http.MethodPost

		body = `{"data":{"attributes":{"reason":"client-canary"}}}`
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/vnd.api+json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s returned %d, want %d", path, rec.Code, want)
	}
	return rec.Body.String()
}

func TestLocalLockRoutes(t *testing.T) {
	t.Parallel()
	env := newRepeatWithAuth(t, twoTokenAuthenticator{})
	id := env.ws.ID.String()
	taken := localRequest(t, env.handler, id+"/actions/lock", "token-a", http.StatusOK)
	ws, err := env.store.GetWorkspaceByID(t.Context(), env.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	lock := ws.Lock
	checkLocalBinding(t, lock, taken, localRequest(t, env.handler, id, "token-b", http.StatusOK))
	before := env.snapshot(t)
	conflict := localRequest(t, env.handler, id+"/actions/lock", "token-b", http.StatusConflict)
	checkLocalConflict(t, conflict, id, "tester", lock.ID)
	if env.snapshot(t) != before {
		t.Error("repeat changed revision or audit")
	}
	localRequest(t, env.handler, id+"/actions/unlock", "token-a", http.StatusOK)
	next := localRequest(t, env.handler, id+"/actions/lock", "token-b", http.StatusOK)
	if strings.Contains(next, lock.ID) || !strings.Contains(next, localReason) {
		t.Error("reacquisition reused the previous ID or lost the reason")
	}
}

func checkLocalBinding(t *testing.T, lock workspace.Lock, taken, read string) {
	t.Helper()
	if lock.ID == "" || lock.LockedAt.IsZero() || lock.Holder != "tester" || lock.TokenID != "tok-a" ||
		lock.JobID != "" ||
		lock.Reason != localReason {
		t.Error("wrong persisted local binding or reason")
	}
	for _, body := range []string{taken, read} {
		for _, field := range []string{`"lock-holder":"tester"`, `"lock-id":"` + lock.ID + `"`, `"lock-reason":"` + localReason + `"`} {
			if !strings.Contains(body, field) {
				t.Errorf("missing %s", field)
			}
		}
		if strings.Contains(body, "tok-a") || strings.Contains(body, "client-canary") {
			t.Error("exposed token binding or client reason")
		}
	}
}

type localConflict struct {
	Code   string            `json:"code"`
	Status string            `json:"status"`
	Detail string            `json:"detail"`
	Meta   map[string]string `json:"meta"`
}

func checkLocalConflict(t *testing.T, body, id, holder, lockID string) {
	t.Helper()
	var doc struct {
		Errors []localConflict `json:"errors"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil || len(doc.Errors) != 1 {
		t.Fatal("want one JSON:API error")
	}
	got := doc.Errors[0]
	if got.Status != "409" || got.Code != "workspace.locked" ||
		got.Detail != "Workspace "+id+" is locked by User "+holder ||
		got.Meta["lockID"] != lockID {
		t.Error("wrong lock conflict or acquisition ID")
	}
	checkConflictFields(t, got, body, lockID)
}

func checkConflictFields(t *testing.T, got localConflict, body, lockID string) {
	t.Helper()
	if lockID != "" &&
		(len(got.Meta) != 1 || strings.Contains(body, "tok-a") || strings.Contains(body, "client-canary") ||
			strings.Contains(body, `"data"`)) {
		t.Error("unexpected conflict fields")
	}
	if lockID == "" && got.Meta != nil {
		t.Error("unexpected error metadata")
	}
}

func TestLocalLockConflictVisibility(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, token, holder string
		change              func(*workspace.Lock)
	}{
		{"job caller", "token-job", "another-principal", func(*workspace.Lock) {}},
		{"no binding", "token-a", "holder-canary", func(l *workspace.Lock) { l.TokenID = "" }},
		{"job holder", "token-a", "holder-canary", func(l *workspace.Lock) { l.JobID = "job-canary" }},
		{"foreign reason", "token-a", "holder-canary", func(l *workspace.Lock) { l.Reason = "reason-canary" }},
		{"custom ID", "token-a", "holder-canary", func(l *workspace.Lock) { l.ID = "id-canary" }},
		{"missing time", "token-a", "holder-canary", func(l *workspace.Lock) { l.LockedAt = time.Time{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lock := workspace.Lock{
				ID:       "lock-abcdefghijklmnopqrst",
				Holder:   "holder-canary",
				TokenID:  "token-canary",
				Reason:   localReason,
				LockedAt: stubWorkspaceTime(),
				JobID:    "",
			}
			tc.change(&lock)
			before := lock
			svc := lockTakingWorkspaces{writeCounter: newWriteCounter(), mu: &sync.Mutex{}, lock: &lock}
			guard, entries := newFakeGuard(nil), newTestAudit()
			h := newTwoTokenHandlerWithAudit(t, svc, guard, entries)
			body := localRequest(t, h, "ws-test123"+"/actions/lock", tc.token, http.StatusConflict)
			checkLocalConflict(t, body, "ws-test123", tc.holder, "")
			if before != lock || len(guard.seen)+len(guard.jobSeen)+len(entries.entries) != 0 {
				t.Error("refusal wrote lock")
			}
			checkPrivateFields(t, body, lock)
			if tc.token == "token-job" && strings.Contains(body, lock.Holder) {
				t.Error("job saw principal")
			}
		})
	}
}

func TestLocalLockRefusingRevision(t *testing.T) {
	t.Parallel()
	lock := workspace.Lock{
		ID:       "lock-abcdefghijklmnopqrst",
		Holder:   "first",
		TokenID:  "token-canary",
		JobID:    "",
		Reason:   localReason,
		LockedAt: stubWorkspaceTime(),
	}
	svc := &lateLockWorkspaces{
		stubWorkspaces: stubWorkspaces{},
		refusal:        &workspace.LockRefusedError{Lock: lock, Err: workspace.ErrLocked},
		laterHolder:    "later-canary",
		lockCalls:      atomic.Int32{},
		readsPreLock:   atomic.Int32{},
	}
	h := newTwoTokenHandler(t, svc, newFakeGuard(nil))
	body := localRequest(t, h, "ws-test123"+"/actions/lock", "token-b", http.StatusConflict)
	checkLocalConflict(t, body, "ws-test123", "first", lock.ID)
	if svc.lockCalls.Load() != 1 || strings.Contains(body, "canary") {
		t.Error("refusal retried or returned unrelated data")
	}
}

type changedLockTarget struct {
	lockTakingWorkspaces

	reads  atomic.Int32
	change func(*workspace.Workspace) error
}

func (s *changedLockTarget) GetByID(ctx context.Context, id workspace.ID) (workspace.Workspace, error) {
	ws, err := s.lockTakingWorkspaces.GetByID(ctx, id)
	if s.reads.Add(1) == 1 {
		return ws, err
	}

	err = s.change(&ws)
	return ws, err
}

var errLocalRead = errors.New("error-canary")

func TestLocalLockTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*workspace.Workspace) error
		status int
		code   string
	}{
		{"namespace", func(w *workspace.Workspace) error { w.Ref.Namespace = "other"; return nil }, 404, "workspace.not-found"},
		{"unit", func(w *workspace.Workspace) error { w.Ref.Name = "other"; return nil }, 404, "workspace.not-found"},
		{"id", func(w *workspace.Workspace) error { w.ID = "ws-other"; return nil }, 404, "workspace.not-found"},
		{"read", func(*workspace.Workspace) error { return errLocalRead }, 500, "server.internal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var lock workspace.Lock
			base := lockTakingWorkspaces{writeCounter: newWriteCounter(), mu: &sync.Mutex{}, lock: &lock}
			svc := &changedLockTarget{
				lockTakingWorkspaces: base,
				reads:                atomic.Int32{},
				change:               tc.change,
			}
			guard, entries := newFakeGuard(nil), newTestAudit()
			h := newTwoTokenHandlerWithAudit(t, svc, guard, entries)
			body := localRequest(t, h, "ws-test123"+"/actions/lock", "token-a", tc.status)
			if !strings.Contains(body, `"code":"`+tc.code+`"`) || strings.Contains(body, "canary") ||
				strings.Contains(body, `"data"`) ||
				strings.Contains(body, `"meta"`) {
				t.Error("unexpected error document")
			}
			if lock.Locked() || len(guard.seen)+len(guard.jobSeen)+len(entries.entries) != 0 {
				t.Error("wrong target reached guard, audit or lock")
			}
		})
	}
}

type localAuth struct {
	credential identity.Credential
	job, token string
}

func (a localAuth) AuthenticateToken(ctx context.Context, raw string) (identity.Principal, error) {
	p, err := (twoTokenAuthenticator{}).AuthenticateToken(ctx, raw)
	p.Credential, p.JobID, p.TokenID = a.credential, a.job, a.token
	return p, err
}

func TestLocalLockCredentials(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		auth localAuth
		want string
	}{
		{"default", localAuth{"", "", "bound"}, localReason},
		{"unbound", localAuth{identity.CredentialAccessToken, "", ""}, "client-canary"},
		{"session", localAuth{identity.CredentialSession, "", "bound"}, "client-canary"},
		{"trust", localAuth{identity.CredentialTrustToken, "", "bound"}, "client-canary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newRepeatWithAuth(t, tc.auth)
			localRequest(t, env.handler, env.ws.ID.String()+"/actions/lock", "token-a", http.StatusOK)
			ws, err := env.store.GetWorkspaceByID(t.Context(), env.ws.ID)
			if err != nil || ws.Lock.Reason != tc.want {
				t.Error("wrong credential classification")
			}
		})
	}
}

func TestLocalLockJobRefusal(t *testing.T) {
	t.Parallel()
	for name, auth := range map[string]localAuth{
		"job credential": {identity.CredentialJobToken, "", "bound"},
		"job ID":         {identity.CredentialAccessToken, "job-canary", "bound"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newRepeatWithAuth(t, auth)
			before := env.snapshot(t)
			body := localRequest(t, env.handler, env.ws.ID.String()+"/actions/lock", "token-a", http.StatusForbidden)
			after := env.snapshot(t)
			if !strings.Contains(body, `"code":"access.denied"`) || strings.Contains(body, "canary") ||
				strings.Contains(body, `"meta"`) || strings.Contains(body, `"data"`) || after != before {
				t.Error("wrong refusal or changed revision or audit")
			}
		})
	}
}

func checkPrivateFields(t *testing.T, body string, lock workspace.Lock) {
	t.Helper()
	for _, secret := range []string{lock.ID, lock.Reason, "token-canary", "job-canary", "client-canary", `"data"`} {
		if strings.Contains(body, secret) {
			t.Error("conflict exposed private data")
		}
	}
}
