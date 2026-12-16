package tfe_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestUploadRoutes_ScopeUnchanged(t *testing.T) {
	t.Parallel()
	routes := map[string]tfe.Route{}
	for _, route := range newProductionHandler(t).Routes() {
		routes[route.Method+" "+route.Path] = route
	}
	checkUploadRoutesDeclared(t, routes)
	for _, path := range uploadPatterns() {
		if a := routes[path].Actions; len(a) != 1 || a[0] != identity.ActionUnitWrite {
			t.Errorf("%s actions = %v", path, a)
		}
	}
}

func TestUploadRoute_MergeRefusalAudit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{workspace.ErrClaimEnded, 409, "claim.ended"},
		{workspace.ErrBaseSuperseded, 409, "state-version.base-superseded"},
		{errors.Join(workspace.ErrInstanceConflict, workspace.ErrConcurrentModification), 409, "state-version.instance-conflict"},
		{workspace.ErrWholeUnitLocked, 423, "state-version.whole-unit-locked"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			store := new(memAuditStore)
			rec := putDeniedUpload(t, newDenialHandler(t, tc.err, store))
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("got %d %s", rec.Code, rec.Body)
			}
			entries := deniedEntries(store)
			if len(entries) != 1 || entries[0].Subject != "tester" || entries[0].Namespace != "acme" ||
				entries[0].Action != string(identity.ActionUnitWrite) ||
				!strings.Contains(entries[0].Reason, tc.code) {
				t.Fatalf("denials = %+v", entries)
			}
		})
	}
}

type uploadAudit struct{ memAuditStore }

func (s *uploadAudit) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	var f namespace.Fence
	f.Namespace = audit.ServerScope
	return s.Append(ctx, f, e)
}

func TestUploadRoute_DenialAudit(t *testing.T) {
	t.Parallel()
	store := new(uploadAudit)
	h := newDenialHandler(t, workspace.ErrUploadDenied, store)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, uploadRequest(t, "/api/v2/state-uploads/sv-test123/malformed", "state"))
	checkJSONAPIError(t, rec, http.StatusForbidden)
	entries := deniedEntries(&store.memAuditStore)
	if len(entries) != 1 || entries[0].Subject != "state-upload-capability" ||
		entries[0].Action != string(identity.ActionUnitWrite) ||
		entries[0].Reason == "" {
		t.Fatalf("denials = %+v", entries)
	}
}

func TestClaimMergeAdapter_HostileInput(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := sealedTestStore(t)
	namespaces := sealedTestNamespaces(t, store)
	svc := sealedTestWorkspaces(t, store, namespaces, sealedTestSecrets(t, store, namespaces), sealedTestBlobs(t))
	ws := sealedTestWorkspace(t, store, namespaces, svc)
	handler := newTwoTokenHandler(t, svc, newFakeGuard(nil))
	path := "/api/v2/workspaces/" + ws.ID.String()
	create := func(token, body string) createTestResource {
		req := createStateRequest(
			t,
			path+"/state-versions",
			strings.Replace(sealedCreateBody(body), `"serial":4`, `"serial":5`, 1),
		)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return decodeCreateDoc(t, rec).Data
	}
	baseBody := stateWithOutputs("{}")
	baseReq := createStateRequest(t, path+"/state-versions", sealedCreateBody(baseBody))
	baseReq.Header.Set("Authorization", "Bearer token-a")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, baseReq)
	base := decodeCreateDoc(t, rec).Data
	putUploadPath(t, handler, base.Attributes.UploadURL, baseBody)
	if _, err := svc.Unlock(ctx, ws.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	ns, err := namespaces.Get(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := workspace.NewClaimRegistry(
		workspace.ClaimRegistryConfig{
			Workspaces: store,
			Versions:   store,
			Deleted:    nil,
			Manual:     nil,
			Store:      store,
			Now:        nil,
			Lease:      0,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		var entry audit.Entry
		entry.Namespace = "acme"
		entry.Subject = "tester"
		entry.Action = "unit:claim-register"
		entry.Object = "unit:opentofu:acme/web"
		entry.Channel = audit.ChannelAPI
		entry.Kind = audit.KindChange
		entry.Outcome = audit.OutcomeSuccess
		_, err = registry.Register(
			ctx,
			&workspace.RegisterClaimRequest{
				WorkspaceID: ws.ID,
				Base:        workspace.StateVersionID(base.ID),
				Addresses:   []string{"aws_instance." + name},
				Replace:     false,
				Principal:   "tester",
				JobID:       "job-" + name,
				Trigger:     "",
				ViaJobToken: true,
				Audit:       entry,
			},
			ns.Fence(),
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = svc.Lock(ctx, ws.ID, "tester", "apply"); err != nil {
		t.Fatal(err)
	}
	body := func(name string) string {
		return strings.Replace(
			strings.Replace(baseBody, `"serial":4`, `"serial":5`, 1),
			`"resources":[]`,
			`"resources":[{"mode":"managed","type":"aws_instance","name":"`+name+`","provider":"aws","instances":[{"attributes":{"id":"`+name+`"}}]}]`,
			1,
		)
	}
	a, b := create("token-job-a", body("a")), create("token-job", body("b"))
	send := func(target, content string, status int) {
		req := uploadRequest(t, target+"?claim=foreign", content)
		req.Header.Set("X-Claim-Id", "foreign")
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, req)
		if result.Code != status {
			t.Fatalf("upload = %d, want %d: %s", result.Code, status, result.Body)
		}
	}
	send(strings.Replace(a.Attributes.UploadURL, a.ID, b.ID, 1), body("a"), 403)
	send(a.Attributes.UploadURL, body("a"), 200)
	send(a.Attributes.UploadURL, body("b"), 403)
	currentReq := authenticatedGet(t, path+"/current-state-version")
	currentReq.Header.Set("Authorization", "Bearer token-job")
	current := httptest.NewRecorder()
	handler.ServeHTTP(current, currentReq)
	if got := decodeStateDoc(t, current, http.StatusOK).Data.ID; got != base.ID {
		t.Fatalf("job base = %s, want %s", got, base.ID)
	}
	send(b.Attributes.UploadURL, body("b"), 200)
	checkMergedInstances(t, svc, ws.ID)
}

func checkMergedInstances(t *testing.T, svc *workspace.Service, id workspace.ID) {
	t.Helper()
	ctx := t.Context()
	latest, err := svc.Current(ctx, id)
	if err != nil || latest.Serial != 6 {
		t.Fatalf("serial = %d, error = %v", latest.Serial, err)
	}

	stream, openErr := svc.Open(ctx, latest)
	if openErr != nil {
		t.Fatal(openErr)
	}
	data, readErr := io.ReadAll(stream)
	if closeErr := stream.Close(); closeErr != nil || readErr != nil {
		t.Fatalf("read: %v, close: %v", readErr, closeErr)
	}
	for _, name := range []string{"a", "b"} {
		if !strings.Contains(string(data), `"name":"`+name+`"`) {
			t.Fatalf("missing instance %s", name)
		}
	}
}
