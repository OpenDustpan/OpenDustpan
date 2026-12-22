package tfe_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/dependency"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errAppendBoom is the error of a store whose audit append fails.
var errAppendBoom = errors.New("append audit entry: boom")

// recordingDeleter answers deletes as stubWorkspaces does and records the
// audit entry of each delete. The workspace "broken" fails as a store whose
// audit append fails.
type recordingDeleter struct {
	stubWorkspaces

	entries *[]audit.Entry
}

// Get answers a workspace with no state for each name, so that ForceDelete gives
// the answer of the test.
func (d recordingDeleter) Get(ctx context.Context, ref workspace.Ref) (workspace.Workspace, error) {
	ref.Name = "empty"

	return d.stubWorkspaces.Get(ctx, ref)
}

func (d recordingDeleter) ForceDelete(
	ctx context.Context, ref workspace.Ref, checked workspace.CheckedState, e audit.Entry,
) error {
	*d.entries = append(*d.entries, e)

	if ref.Name.String() == "followers" {
		return dependency.ErrReadFollowers
	}

	if ref.Name.String() == "broken" {
		return errAppendBoom
	}

	return d.stubWorkspaces.ForceDelete(ctx, ref, checked, e)
}

// TestDeleteWorkspace proves the workspace delete route (ADR 47): a delete
// answers 204, a locked workspace or one with a pending state version 409, an
// unknown one 404, and a store whose
// audit append fails 500. Each delete hands one timed change entry to the
// store, which appends it in the delete transaction (ADR 60, fail closed), and
// the handler appends no entry of its own.
func TestDeleteWorkspace(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		workspace string
		wantCode  int
	}{
		{name: "delete", workspace: "web", wantCode: http.StatusNoContent},
		{name: "locked", workspace: "locked", wantCode: http.StatusConflict},
		{name: "pending state version", workspace: "pending", wantCode: http.StatusConflict},
		{name: "unknown", workspace: "ghost", wantCode: http.StatusNotFound},
		{name: "failed follower read", workspace: "followers", wantCode: http.StatusInternalServerError},
		{name: "failed append", workspace: "broken", wantCode: http.StatusInternalServerError},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			appended := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}

			var passed []audit.Entry

			handler, err := tfe.NewHandler(tfe.Config{
				Registry:       nil,
				Authenticator:  storedTokenAuthenticator{},
				Authorizer:     allowAll(),
				AddressGate:    nil,
				Logger:         slog.New(slog.DiscardHandler),
				Namespaces:     newTestNamespaces(t),
				Workspaces:     recordingDeleter{stubWorkspaces: stubWorkspaces{}, entries: &passed},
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

			req := httptest.NewRequestWithContext(
				t.Context(),
				http.MethodDelete,
				"/api/v2/organizations/acme/workspaces/"+tc.workspace,
				http.NoBody,
			)
			req.Header.Set("Authorization", "Bearer test-token")

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("delete answers %d, want %d (body %s)", rec.Code, tc.wantCode, rec.Body.String())
			}

			if tc.workspace == "followers" {
				checkFollowerRefusal(t, rec, appended.entries)
			} else if len(appended.entries) != 0 {
				t.Fatalf("entries appended by the handler = %d, want 0: the store appends", len(appended.entries))
			}

			checkPassedChangeEntry(t, passed, "opentofu:acme/"+tc.workspace)
		})
	}
}

func checkFollowerRefusal(t *testing.T, rec *httptest.ResponseRecorder, entries []audit.Entry) {
	t.Helper()
	const want = `{"errors":[{"status":"500","code":"server.internal","title":"internal error","detail":"internal error"}]}`
	if strings.TrimSpace(rec.Body.String()) != want || len(entries) != 1 {
		t.Fatal("want one internal error and one refusal")
	}
	e := entries[0]
	if e.Namespace != "acme" || e.Object != "opentofu:acme/followers" || e.Action != "unit:manage" ||
		e.TokenID != storedTokenID ||
		e.Kind != audit.KindChange ||
		e.Outcome != audit.OutcomeDenied ||
		len(e.Changes) != 0 ||
		e.Reason != "cannot read declared followers on DELETE /api/v2/organizations/{organization}/workspaces/{workspace}" {
		t.Fatal("wrong denial scope, outcome or reason")
	}
}

// checkPassedChangeEntry checks that the store got exactly one entry: a
// change by unit:manage on object.
func checkPassedChangeEntry(t *testing.T, entries []audit.Entry, object string) {
	t.Helper()

	if len(entries) != 1 {
		t.Fatalf("entries passed to the store = %d, want 1", len(entries))
	}

	got := entries[0]
	if got.Kind != audit.KindChange || got.Action != string(identity.ActionUnitManage) ||
		got.Object != object || got.Namespace != "acme" || got.Outcome != audit.OutcomeSuccess {
		t.Fatalf("audit entry = %+v, want a change by unit:manage on %s", got, object)
	}

	if got.TokenID != storedTokenID {
		t.Fatalf("token ID of the entry = %q, want the token of the request %q", got.TokenID, storedTokenID)
	}
}

// storedTokenID is the ID of the stored access token of the test token.
const storedTokenID = "tok-delete-1"

// storedTokenAuthenticator signs in the test token as a stored access token
// with an ID, so an entry can show which token acted.
type storedTokenAuthenticator struct{}

func (storedTokenAuthenticator) AuthenticateToken(ctx context.Context, raw string) (identity.Principal, error) {
	p, err := tokenAuthenticator{}.AuthenticateToken(ctx, raw)
	p.TokenID = storedTokenID

	return p, err
}
