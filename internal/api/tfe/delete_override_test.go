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
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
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
}

func (c countedWorkspaces) CheckState(context.Context, workspace.Ref) (workspace.CheckedState, error) {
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
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			appended := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}

			var passed []audit.Entry

			handler, err := tfe.NewHandler(tfe.Config{
				Registry:      nil,
				Authenticator: storedTokenAuthenticator{},
				Authorizer:    tc.auth,
				AddressGate:   nil,
				Logger:        slog.New(slog.DiscardHandler),
				Namespaces:    newTestNamespaces(t),
				Workspaces: countedWorkspaces{
					stubWorkspaces: stubWorkspaces{}, count: tc.count, countErr: tc.countErr, refusal: tc.refusal,
					entries: &passed,
				},
				OutputChecker:  nil,
				BaseURL:        baseurl.Resolver{},
				Audit:          appended,
				OnAuditFailure: nil,
				Gate:           nil,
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
