package tfe_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errPolicyBoom is the error of an authorizer that does not answer.
var errPolicyBoom = errors.New("read the grants: boom")

// countedWorkspaces answers count for each workspace, and records the entries of
// the deletes. A non-nil refusal is the answer of each delete.
type countedWorkspaces struct {
	stubWorkspaces

	count    workspace.ResourceCount
	countErr error
	refusal  error
	entries  *[]audit.Entry
	// size is the size of the current state, and zero means no state.
	size    int64
	sizeErr error
	// onCount, when set, runs at each count.
	onCount func()
}

func (c countedWorkspaces) StateSize(context.Context, workspace.Ref) (int64, error) {
	return c.size, c.sizeErr
}

func (c countedWorkspaces) CheckState(context.Context, workspace.Ref) (workspace.CheckedState, error) {
	if c.onCount != nil {
		c.onCount()
	}

	if c.countErr != nil {
		return workspace.CheckedState{}, c.countErr
	}

	checked, err := workspace.NewCheckedState("ws-1", "sv-1", c.count)
	if err != nil {
		return checked, fmt.Errorf("count of the test: %w", err)
	}

	return checked, nil
}

func (c countedWorkspaces) ForceDelete(
	_ context.Context, _ workspace.Ref, checked workspace.CheckedState, e audit.Entry,
) error {
	if err := checked.Validate(); err != nil {
		return fmt.Errorf("checked state of the test: %w", err)
	}

	*c.entries = append(*c.entries, e)

	return c.refusal
}

// brokenAuthorizer fails for one action, and allows each other one.
type brokenAuthorizer struct {
	selectiveAuthorizer

	action identity.Action
}

func (b brokenAuthorizer) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if action == b.action {
		return errPolicyBoom
	}

	return b.selectiveAuthorizer.Authorize(ctx, p, action, obj)
}

// overrideLimit is an authorizer with an access limit that forbids
// unit:delete-forced. It allows each other action.
type overrideLimit struct{ selectiveAuthorizer }

func (l overrideLimit) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if action == identity.ActionUnitDeleteForced {
		return fmt.Errorf("%w: %w", identity.ErrDenied, &gate.RefusalError{
			Err: gate.ErrLimited, Record: "gdr-1", Messages: []string{"limit no-force forbids it"}, Job: nil,
		})
	}

	return l.selectiveAuthorizer.Authorize(ctx, p, action, obj)
}

// TestForcedDeleteOfAWorkspaceWithResourcesNeedsTheOverride sends the request of
// tofu workspace delete -force. A caller with unit:manage and without
// unit:delete-forced deletes only a workspace that has no resources.
func TestForcedDeleteOfAWorkspaceWithResourcesNeedsTheOverride(t *testing.T) {
	t.Parallel()

	const (
		manage   = string(identity.ActionUnitManage)
		override = string(identity.ActionUnitDeleteForced)
	)

	denied := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitDeleteForced: true}}
	broken := brokenAuthorizer{selectiveAuthorizer: allowAll(), action: identity.ActionUnitDeleteForced}

	for name, tc := range map[string]struct {
		auth     identity.Authorizer
		count    workspace.ResourceCount
		countErr error
		refusal  error
		wantCode int
		wantBody string
		// passed is the action of the entry that the service gets, and refused
		// the action of the denied entry. An empty one means no entry.
		passed, refused string
	}{
		"no resources, no override": {
			denied, workspace.ResourcesNone, nil, nil, http.StatusNoContent, "", manage, "",
		},
		"resources, override": {
			allowAll(), workspace.ResourcesSome, nil, nil, http.StatusNoContent, "", override, "",
		},
		"not readable, override": {
			allowAll(), workspace.ResourcesNotReadable, nil, nil, http.StatusNoContent, "", override, "",
		},
		"resources, no override": {
			denied, workspace.ResourcesSome, nil, nil, http.StatusForbidden, "tofu destroy", "", override,
		},
		"not readable, no override": {
			denied, workspace.ResourcesNotReadable, nil, nil, http.StatusForbidden, "unit:delete-forced", "", override,
		},
		"resources, an access limit": {
			overrideLimit{allowAll()},
			workspace.ResourcesSome, nil, nil, http.StatusForbidden,
			"limit no-force forbids it (error gate.limited, decision record gdr-1)", "", override,
		},
		"the authorizer fails": {
			broken, workspace.ResourcesSome, nil, nil, http.StatusInternalServerError, "internal error", "", override,
		},
		"the count fails": {
			allowAll(), 0, errAppendBoom, nil, http.StatusInternalServerError, "internal error", "", "",
		},
		"the state changes after the check": {
			allowAll(), workspace.ResourcesNone, nil, workspace.ErrStateChanged, http.StatusConflict,
			"Run the command again.", manage, "",
		},
		"the service alone finds the refusal, no override": {
			denied, workspace.ResourcesNone, nil, workspace.ErrDeleteOverride, http.StatusForbidden,
			"unit:delete-forced", manage, override,
		},
		"the service alone finds the refusal, override": {
			allowAll(), workspace.ResourcesNone, nil, workspace.ErrDeleteOverride, http.StatusConflict,
			"Run the command again.", manage, "",
		},
		"the service alone finds the refusal, the authorizer fails": {
			broken, workspace.ResourcesNone, nil, workspace.ErrDeleteOverride, http.StatusInternalServerError,
			"internal error", manage, override,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			appended := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}

			var passed []audit.Entry

			handler := newDeleteHandler(t, tc.auth, countedWorkspaces{
				stubWorkspaces: stubWorkspaces{}, count: tc.count, countErr: tc.countErr, refusal: tc.refusal,
				entries: &passed, size: 0, sizeErr: nil, onCount: nil,
			}, appended, nil)

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, workspaceRequest(
				t, http.MethodDelete, "/api/v2/organizations/acme/workspaces/web", "",
			))

			if rec.Code != tc.wantCode || !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Fatalf("delete answers %d %s, want %d with %q", rec.Code, rec.Body, tc.wantCode, tc.wantBody)
			}

			if strings.Contains(rec.Body.String(), "boom") {
				t.Errorf("body = %s, want no text of the internal error", rec.Body)
			}

			checkOneAction(t, "service", passed, tc.passed, audit.OutcomeSuccess)
			checkOneAction(t, "handler", appended.entries, tc.refused, audit.OutcomeDenied)
		})
	}
}

// newDeleteHandler returns a handler that deletes through ws.
func newDeleteHandler(
	t *testing.T, auth identity.Authorizer, ws tfe.WorkspaceService, log *memAuditStore, budget *bodygate.Gate,
) *tfe.Handler {
	t.Helper()

	handler, err := tfe.NewHandler(tfe.Config{
		Registry:       nil,
		Authenticator:  storedTokenAuthenticator{},
		Authorizer:     auth,
		AddressGate:    nil,
		Logger:         slog.New(slog.DiscardHandler),
		Namespaces:     newTestNamespaces(t),
		Workspaces:     ws,
		OutputChecker:  nil,
		BaseURL:        baseurl.Resolver{},
		Audit:          log,
		OnAuditFailure: nil,
		Gate:           budget,
		MaxStateBytes:  0,
		DenialLimiter:  nil,
		Sessions:       nil,
		SessionPolicy:  nil,
		StateGuard:     stategate.Off("the test keeps no gates"),
		Placer:         testPlacer(),
		Pools:          nil,
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}

	return handler
}

// TestDeleteHoldsTheBudgetOfItsState reads the reserved bytes during the count and
// after the answer. A delete must not hold more than its state costs, and must give
// back all of it, also after a refusal.
func TestDeleteHoldsTheBudgetOfItsState(t *testing.T) {
	t.Parallel()

	denied := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitDeleteForced: true}}

	for name, tc := range map[string]struct {
		size, budget, want int64
		count              workspace.ResourceCount
		refusal, sizeErr   error
		wantCode           int
	}{
		"no state in a full budget": {0, 1, 0, workspace.ResourcesNone, nil, nil, http.StatusNoContent},
		"small state":               {100, 100, 100, workspace.ResourcesNone, nil, nil, http.StatusNoContent},
		"large state": {
			64 << 20, bodygate.StreamCost, bodygate.StreamCost, workspace.ResourcesNone, nil, nil, http.StatusNoContent,
		},
		"refused": {100, 100, 100, workspace.ResourcesSome, nil, nil, http.StatusForbidden},
		"changed": {
			100, 100, 100, workspace.ResourcesNone, workspace.ErrStateChanged, nil, http.StatusConflict,
		},
		"no room": {101, 100, -1, workspace.ResourcesNone, nil, nil, http.StatusServiceUnavailable},
		"the size is not known": {
			0, 100, -1, workspace.ResourcesNone, nil, errAppendBoom, http.StatusInternalServerError,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var passed []audit.Entry

			budget := bodygate.New(tc.budget)
			held := int64(-1) // No count ran.
			handler := newDeleteHandler(t, denied, countedWorkspaces{
				stubWorkspaces: stubWorkspaces{}, count: tc.count, countErr: nil, refusal: tc.refusal,
				entries: &passed, size: tc.size, sizeErr: tc.sizeErr, onCount: func() { held = budget.InFlight() },
			}, &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}, budget)

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, workspaceRequest(
				t, http.MethodDelete, "/api/v2/organizations/acme/workspaces/web", "",
			))

			if rec.Code != tc.wantCode {
				t.Fatalf("delete answers %d %s, want %d", rec.Code, rec.Body, tc.wantCode)
			}

			if tc.wantCode == http.StatusServiceUnavailable {
				checkBusy(t, rec)
			}

			if held != tc.want {
				t.Errorf("the count holds %d bytes, want %d", held, tc.want)
			}

			if after := budget.InFlight(); after != 0 {
				t.Errorf("the budget holds %d bytes after the answer, want 0", after)
			}
		})
	}
}

// fillBudget holds n bytes of budget until the test ends, for a running request of
// the caller of workspaceRequest.
func fillBudget(t *testing.T, budget *bodygate.Gate, n int64) {
	t.Helper()

	caller, err := storedTokenAuthenticator{}.AuthenticateToken(t.Context(), "test-token")
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}

	lease, err := budget.Open(httptest.NewRecorder(), workspaceRequest(t, http.MethodPost, "/", ""), caller.Subject, n)
	if err != nil {
		t.Fatalf("open the running request: %v", err)
	}

	t.Cleanup(lease.Release)

	if err := lease.Charge(n); err != nil {
		t.Fatalf("fill the budget: %v", err)
	}
}

// TestDeleteInAFullBudget deletes while another request of the same person holds the
// whole budget. The delete of a workspace with no state reads nothing, so it must
// pass. A workspace with a state must wait.
func TestDeleteInAFullBudget(t *testing.T) {
	t.Parallel()

	const full = 100

	for name, tc := range map[string]struct {
		size     int64
		wantCode int
	}{
		"no state": {0, http.StatusNoContent},
		"a state":  {1, http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var passed []audit.Entry

			budget := bodygate.New(full)
			handler := newDeleteHandler(t, allowAll(), countedWorkspaces{
				stubWorkspaces: stubWorkspaces{}, count: workspace.ResourcesNone, countErr: nil, refusal: nil,
				entries: &passed, size: tc.size, sizeErr: nil, onCount: func() {},
			}, &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}, budget)

			req := workspaceRequest(t, http.MethodDelete, "/api/v2/organizations/acme/workspaces/web", "")

			fillBudget(t, budget, full)

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Errorf("delete answers %d %s, want %d", rec.Code, rec.Body, tc.wantCode)
			}

			if held := budget.InFlight(); held != full {
				t.Errorf("the budget holds %d bytes after the answer, want %d", held, full)
			}
		})
	}
}

// damagedOutputs is a store whose current state version has outputs that do not
// open.
type damagedOutputs struct {
	*sqlite.Store
}

func (d damagedOutputs) CurrentStateVersion(
	ctx context.Context, id workspace.ID,
) (workspace.StateVersion, error) {
	sv, err := d.Store.CurrentStateVersion(ctx, id)
	if err != nil {
		return sv, fmt.Errorf("current state of the test: %w", err)
	}

	sv.Outputs = []byte("no sealed outputs")

	return sv, nil
}

// TestDeleteOfAWorkspaceWithDamagedOutputs deletes through the real service. The
// delete does not need the outputs, so damaged outputs must not stop it. With lost
// content too, the server cannot read the state, and the delete needs the override.
func TestDeleteOfAWorkspaceWithDamagedOutputs(t *testing.T) {
	t.Parallel()

	denied := selectiveAuthorizer{deny: map[identity.Action]bool{identity.ActionUnitDeleteForced: true}}

	for name, tc := range map[string]struct {
		auth     identity.Authorizer
		lost     bool
		wantCode int
		refused  string
	}{
		"good content, no override": {denied, false, http.StatusNoContent, ""},
		"lost content, override":    {allowAll(), true, http.StatusNoContent, ""},
		"lost content, no override": {
			denied, true, http.StatusForbidden, string(identity.ActionUnitDeleteForced),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := sealedTestStore(t)
			namespaces := sealedTestNamespaces(t, store)
			blobs := sealedTestBlobs(t)
			secrets := sealedTestSecrets(t, store, namespaces)
			svc := sealedTestWorkspaces(t, damagedOutputs{Store: store}, namespaces, secrets, blobs)
			ws := sealedTestWorkspace(t, store, namespaces, svc)
			sv := uploadTestState(t, svc, ws.ID)

			if tc.lost {
				if err := blobs.Delete(t.Context(), sv.Content); err != nil {
					t.Fatalf("delete the content: %v", err)
				}
			}

			appended := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}
			rec := httptest.NewRecorder()
			newDeleteHandler(t, tc.auth, svc, appended, nil).ServeHTTP(rec, workspaceRequest(
				t, http.MethodDelete, "/api/v2/organizations/acme/workspaces/web", "",
			))

			if rec.Code != tc.wantCode {
				t.Fatalf("delete answers %d %s, want %d", rec.Code, rec.Body, tc.wantCode)
			}

			checkOneAction(t, "handler", appended.entries, tc.refused, audit.OutcomeDenied)
		})
	}
}

// uploadTestState stores a state with outputs and no resources, and unlocks the
// workspace id.
func uploadTestState(t *testing.T, svc *workspace.Service, id workspace.ID) workspace.StateVersion {
	t.Helper()

	content := sealedStateContent()
	// The MD5 of content. An upload of other content fails, so a change of
	// sealedStateContent shows here.
	const contentMD5 = "8c04723452ed794cf01d3e51ee4ae9c0"

	pending, err := svc.BeginState(t.Context(), id, "tester", workspace.NewState{
		MD5:     contentMD5,
		Outputs: []byte(stateCreateOutputs()),
		Lineage: "seed-lineage",
		Serial:  4,
		Force:   false,
	}, workspace.Authority{
		Allow:      namespace.Overrides{Forced: false, Unlocked: false},
		Record:     nil,
		HeldLockID: "",
	})
	if err != nil {
		t.Fatalf("declare the state: %v", err)
	}

	sv, err := svc.Upload(t.Context(), pending.Version.ID, pending.Upload, strings.NewReader(content))
	if err != nil {
		t.Fatalf("upload the state: %v", err)
	}

	if _, err := svc.Unlock(t.Context(), id, "tester"); err != nil {
		t.Fatalf("unlock: %v", err)
	}

	return sv
}

// checkOneAction checks that entries holds one entry with action and outcome, or
// none when action is empty.
func checkOneAction(t *testing.T, of string, entries []audit.Entry, action string, outcome audit.Outcome) {
	t.Helper()

	if action == "" {
		if len(entries) != 0 {
			t.Errorf("entries of the %s = %+v, want none", of, entries)
		}

		return
	}

	if len(entries) != 1 || entries[0].Action != action || entries[0].Outcome != outcome {
		t.Errorf("entries of the %s = %+v, want one %s with %s", of, entries, outcome, action)
	}
}
