package inventory_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const holdStamp = "deletedAt=1970-01-01T00:00:00.123Z"

type deletedHTTPStore struct {
	ns      namespace.Namespace
	row     coreinventory.DeletedEntry
	preview *changeholdsvc.DeletedPreview
	commit  *changeholdsvc.DeletedSnapshot
}

func (s *deletedHTTPStore) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return s.ns, nil
}

func (s *deletedHTTPStore) GetDeletedUnit(
	context.Context,
	namespace.Name,
	string,
	string,
) (coreinventory.DeletedEntry, error) {
	return s.row, nil
}

func (s *deletedHTTPStore) CommitDeletedHolds(ctx context.Context, g *changeholdsvc.DeletedAuthorization) error {
	snap, err := g.Take(ctx)
	s.commit = snap
	return err
}

func (s *deletedHTTPStore) DeletedReleaseOpenings(
	_ context.Context,
	g changeholdsvc.DeletedPreviewTarget,
) ([]changeholdsvc.ReleaseOpening, error) {
	target, err := g.Take()
	if err != nil {
		return nil, err
	}
	s.preview = target
	return []changeholdsvc.ReleaseOpening{
		{Job: "job-private", Reason: changehold.OpenRestored, OpenedAt: time.Unix(1, 0)},
	}, nil
}

type deletedHTTP struct {
	api     http.Handler
	live    *memReader
	deleted *memDeleted
	store   deletedHTTPStore
	log     *testAudit
	guard   *recordingGuard
}

func newDeletedHTTP(t *testing.T, deny identity.Action) *deletedHTTP {
	t.Helper()
	var f deletedHTTP
	f.live = &memReader{entries: nil, err: nil}
	f.log = newTestAudit()
	f.guard = newRecordingGuard(nil)
	auth := deletedHTTPPolicy{releasePolicy{identity.AdminOnly{}, deny}}
	cfg, _ := guardedConfig(
		t,
		guardSpec{
			entries:      nil,
			authz:        auth,
			lifecycleErr: nil,
			scope:        fixedScope{err: nil, ids: nil, all: true},
			guard:        f.guard,
		},
	)
	f.store.row = coreinventory.DeletedEntry{
		Namespace:  "acme",
		Name:       "network",
		UnitID:     "ws-1",
		Tool:       workspace.InventoryTool,
		DeletedAt:  time.UnixMilli(123).UTC(),
		PurgeAfter: time.Time{},
	}
	f.deleted = &memDeleted{entries: []coreinventory.DeletedEntry{f.store.row}}
	cfg.Deleted, cfg.Units, cfg.Authenticator, cfg.Audit = f.deleted, f.live, releaseCaller{tokenAuthenticator{}}, f.log
	h, err := newCheckedHandler(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	svc := changeholdsvc.NewDeletedReleaseService(
		changeholdsvc.ReleaseGuard{Authorizer: auth, Audit: f.log},
		&f.store,
	)
	f.api = h.DeletedHoldForTest(svc)
	f.store.ns, err = cfg.Namespaces.Get(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	return &f
}

func (f *deletedHTTP) call(t *testing.T, method, query, body string) *httptest.ResponseRecorder {
	t.Helper()
	path := strings.Replace(holdURL, "ws-1", f.store.row.UnitID, 1)
	if method == http.MethodPost {
		path += "/release"
	}
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.URL.RawQuery = query
	r.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	f.api.ServeHTTP(w, r)
	return w
}

func TestDeletedHoldHTTPBindsBothRequests(t *testing.T) {
	t.Parallel()
	f := newDeletedHTTP(t, "")
	w := f.call(t, http.MethodGet, holdStamp, "")
	p := f.store.preview
	if w.Code != http.StatusOK || p == nil || p.Owner != f.store.ns.ID || !p.DeletedAt.Equal(f.store.row.DeletedAt) ||
		len(f.guard.seen) != 0 {
		t.Fatalf("preview %d: %s, grant %+v", w.Code, w.Body, p)
	}
	checkPreviewBody(t, w, 1, http.StatusOK, "1970-01-01T00:00:00.123Z")
	checkDeletedPost(t, f, p)
}

func checkDeletedPost(t *testing.T, f *deletedHTTP, p *changeholdsvc.DeletedPreview) {
	t.Helper()
	w := f.call(t, http.MethodPost, holdStamp, releaseBody)
	snap := f.store.commit
	if w.Code != http.StatusNoContent || snap == nil || snap.Owner != p.Owner || !snap.Deleted.Equal(p.DeletedAt) ||
		snap.Release.Unit != p.Unit ||
		snap.Release.Fence != p.Fence {
		t.Fatalf("commit %d: %s, snapshot %+v", w.Code, w.Body, snap)
	}
	checkReleaseInput(t, snap.Release)
	if len(f.guard.seen) != 1 || f.guard.seen[0].Unit != p.Unit || f.guard.seen[0].Operation != gate.OperationUnlock ||
		f.guard.seen[0].Action != identity.ActionUnitWriteForced {
		t.Fatalf("wrong gate: %+v", f.guard.seen)
	}
}

func (f *deletedHTTP) refused(t *testing.T, r *httptest.ResponseRecorder, status int) {
	t.Helper()
	if r.Code != status || f.store.commit != nil || f.store.preview != nil || len(f.log.entries) != 1 ||
		f.log.entries[0].Outcome != audit.OutcomeDenied ||
		strings.Contains(r.Body.String(), "job-private") {
		t.Fatalf(
			"status %d: %s, preview %+v, commit %+v, audit %+v",
			r.Code,
			r.Body,
			f.store.preview,
			f.store.commit,
			f.log.entries,
		)
	}
}

func TestDeletedHoldHTTPRejectsAmbiguousSelection(t *testing.T) {
	t.Parallel()
	for _, query := range []string{"", "deletedAt=", "deletedAt=%ff", "deletedAt=%zz", holdStamp + "&" + holdStamp, holdStamp + "&other=1", holdStamp + "&=bad", holdStamp + "&bad=%zz", "deletedAt=1970-01-01T00:00:00.1234Z", "deletedAt=1970-01-01T00:00:00.124Z"} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				f := newDeletedHTTP(t, "")
				f.refused(t, f.call(t, method, query, releaseBody), http.StatusNotFound)
			}
		})
	}
}

func TestDeletedHoldHTTPRechecksIdentity(t *testing.T) {
	t.Parallel()
	for name, alter := range map[string]func(*deletedHTTP){
		"deleted again": func(f *deletedHTTP) { f.store.row.DeletedAt = f.store.row.DeletedAt.Add(time.Millisecond) },
		"missing":       func(f *deletedHTTP) { f.deleted.entries = nil },
		"live as well": func(f *deletedHTTP) {
			f.live.entries = map[namespace.Name][]coreinventory.Entry{"acme": {releaseUnit()}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newDeletedHTTP(t, "")
			alter(f)
			f.refused(t, f.call(t, http.MethodPost, holdStamp, releaseBody), http.StatusNotFound)
		})
	}
}

func TestDeletedHoldHTTPAuthorizationAndGate(t *testing.T) {
	t.Parallel()
	for _, deny := range []identity.Action{identity.ActionNamespaceRead, identity.ActionUnitRead, identity.ActionJobRead, identity.ActionUnitWriteForced} {
		f := newDeletedHTTP(t, deny)
		status := http.StatusNotFound
		if deny == identity.ActionUnitWriteForced {
			status = http.StatusForbidden
		}
		f.refused(t, f.call(t, http.MethodGet, holdStamp, ""), status)
	}
	f := newDeletedHTTP(t, "")
	f.guard.err = guardRefusals()[0].err
	f.refused(t, f.call(t, http.MethodPost, holdStamp, releaseBody), http.StatusForbidden)
	f = newDeletedHTTP(t, "")
	f.refused(t, f.call(t, http.MethodPost, holdStamp, "{}"), http.StatusBadRequest)
}

func TestDeletedHoldHTTPStaleNamespaceAudit(t *testing.T) {
	t.Parallel()
	for _, change := range []func(*namespace.Namespace){
		func(ns *namespace.Namespace) { ns.ID = namespace.NewID() },
		func(ns *namespace.Namespace) { ns.FailoverVersion++ },
	} {
		f := newDeletedHTTP(t, "")
		change(&f.store.ns)
		f.refused(t, f.call(t, http.MethodPost, holdStamp, releaseBody), http.StatusNotFound)
		if e := f.log.entries[0]; e.Namespace != audit.ServerScope || e.ObjectID != "" {
			t.Fatalf("stale target leaked to namespace audit: %+v", e)
		}
	}
}

func TestDeletedHoldHTTPPersonOnly(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, by := range []string{"agent", "job"} {
			f := newDeletedHTTP(t, "")
			path := holdURL
			if method == http.MethodPost {
				path += "/release"
			}
			ctx := t.Context()
			if by == "job" {
				ctx = workspace.WithJob(ctx, "job-current")
			}
			r := httptest.NewRequestWithContext(ctx, method, path+"?"+holdStamp, strings.NewReader(releaseBody))
			r.Header.Set("Authorization", "Bearer test-token")
			if by == "agent" {
				r.Header.Set("Dustpan-Channel", "agent")
			}
			w := httptest.NewRecorder()
			f.api.ServeHTTP(w, r)
			f.refused(t, w, http.StatusForbidden)
		}
	}
}

type deletedHTTPPolicy struct{ releasePolicy }

func (p deletedHTTPPolicy) Authorize(
	ctx context.Context,
	principal identity.Principal,
	a identity.Action,
	obj identity.Object,
) error {
	if obj.UnitID() == "stk-1" && obj.Tool() == stack.InventoryTool && obj.Namespace() == "acme" &&
		obj.UnitName() == "web/prod" &&
		p.deny != a {
		return nil
	}
	return p.releasePolicy.Authorize(ctx, principal, a, obj)
}

func TestDeletedHoldHTTPStack(t *testing.T) {
	t.Parallel()
	f := newDeletedHTTP(t, "")
	f.store.row.Tool, f.store.row.UnitID, f.store.row.Name = stack.InventoryTool, "stk-1", "web/prod"
	f.deleted.entries[0] = f.store.row
	preview := f.call(t, http.MethodGet, holdStamp, "")
	post := f.call(t, http.MethodPost, holdStamp, releaseBody)
	snap := f.store.commit
	if preview.Code != http.StatusOK || post.Code != http.StatusNoContent || snap == nil || f.store.preview == nil ||
		f.store.preview.Unit != snap.Release.Unit ||
		snap.Release.Unit.UnitID() != "stk-1" ||
		snap.Release.Unit.Tool() != stack.InventoryTool {
		t.Fatalf("stack preview %d %s, post %d %s", preview.Code, preview.Body, post.Code, post.Body)
	}
}
