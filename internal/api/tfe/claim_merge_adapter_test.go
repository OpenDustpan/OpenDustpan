package tfe_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/tfe"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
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
	blobs := sealedTestBlobs(t)
	svc := sealedTestWorkspaces(t, store, namespaces, sealedTestSecrets(t, store, namespaces), blobs)
	ws := sealedTestWorkspace(t, store, namespaces, svc)
	records := newTestAudit()
	handler := newTwoTokenHandlerWithAudit(t, svc, newFakeGuard(nil), records)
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
			`"resources":[{"mode":"managed","type":"aws_instance","name":"`+name+`","provider":"aws","instances":[{"attributes":{"id":"`+name+`","input":"sensitive-test-`+name+`"},"sensitive_attributes":[[{"type":"get_attr","value":"input"}]]}]}]`,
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
	badJSON := create("token-job-a", "{")
	send(badJSON.Attributes.UploadURL, "{", 422)
	badLineage := strings.Replace(body("a"), "seed-lineage", "wrong", 1)
	wrong := create("token-job-a", badLineage)
	send(wrong.Attributes.UploadURL, badLineage, 423)
	expired := create("token-job-a", body("a"))
	send(strings.Replace(a.Attributes.UploadURL, a.ID, b.ID, 1), body("a"), 403)
	checkDeniedUpload(t, records, "state-upload-capability", "", "")
	checkRefusedMerge(t, store, ns.Fence(), a.ID, base.ID)
	send(a.Attributes.UploadURL, body("a"), 200)
	send(a.Attributes.UploadURL, body("b"), 403)
	checkDeniedUpload(t, records, "tester", "job-a", a.ID)
	checkEndedClaim(
		t,
		registry,
		ns.Fence(),
		svc,
		ws.ID,
		func() { send(expired.Attributes.UploadURL, body("a"), 409) },
	)
	currentReq := authenticatedGet(t, path+"/current-state-version")
	currentReq.Header.Set("Authorization", "Bearer token-job")
	current := httptest.NewRecorder()
	handler.ServeHTTP(current, currentReq)
	if got := decodeStateDoc(t, current).Data.ID; got != base.ID {
		t.Fatalf("job base = %s, want %s", got, base.ID)
	}
	send(b.Attributes.UploadURL, body("b"), 200)
	checkMergedInstances(t, svc, ws.ID)
	checkMergedSealing(t, sealedTestEnv{handler: handler, store: store, blobs: blobs, ws: ws}, b.ID)
	checkMergeHistory(t, store, ws.ID.String(), a.ID, base.ID)
}

func checkMergeHistory(t *testing.T, store *sqlite.Store, id, first, base string) {
	t.Helper()
	ctx := t.Context()
	versions, err := store.VersionHistory(ctx, "acme", id, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(versions) != 3 {
		t.Fatalf("history = %+v, error %v", versions, err)
	}
	if versions[0].ParentVersionID != first || versions[1].ParentVersionID != base || versions[2].ClaimID != "" {
		t.Fatalf("parents = %+v", versions)
	}
	listing, err := store.List(ctx, "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range versions[:2] {
		if v.BaseVersionID != base || v.ClaimID == "" || v.JobID == "" || v.ClaimID == versions[1-i].ClaimID {
			t.Fatalf("claim = %+v", v)
		}
		checkMergeEntry(t, listing, v)
	}
}

func checkMergeEntry(t *testing.T, listing audit.Listing, v inventory.VersionRecord) {
	t.Helper()
	count := 0
	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Version == v.VersionID && e.JobID == v.JobID && e.Reason == "merged" && e.Outcome == audit.OutcomeSuccess {
			count++
			fields := map[string]string{}
			for _, c := range e.Changes {
				fields[c.Key] = c.New
			}
			if fields["claimID"] != v.ClaimID || fields["baseVersionID"] != v.BaseVersionID ||
				fields["parentVersionID"] != v.ParentVersionID {
				t.Fatalf("audit changes = %v", fields)
			}
		}
	}
	if count != 1 {
		t.Fatalf("version %s has %d audit entries", v.VersionID, count)
	}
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
		if !strings.Contains(string(data), `"name":"`+name+`"`) ||
			!strings.Contains(string(data), "sensitive-test-"+name) {
			t.Fatalf("missing instance %s", name)
		}
	}
}

// A missing audit time invalidates the entry after the version write. The
// pending version and its capability must still work for the real upload.
func checkRefusedMerge(t *testing.T, store *sqlite.Store, fence namespace.Fence, id, base string) {
	t.Helper()
	ctx := t.Context()
	sv, err := store.GetStateVersion(ctx, workspace.StateVersionID(id))
	if err != nil {
		t.Fatal(err)
	}
	claims, err := store.ListClaims(ctx, sv.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	var claimID string
	for i := range claims {
		if claims[i].JobID == sv.Origin.Job {
			claimID = claims[i].ID
		}
	}
	sv.ClientEncrypted = workspace.NewClientEncrypted(false)
	sv.FinalizedAt = sv.CreatedAt.Add(time.Second)
	sv.Status = workspace.StatusFinalized
	commit := workspace.ClaimFinalize{Expect: workspace.StateVersionID(base), ClaimID: claimID, Now: time.Time{}}
	if err = store.FinalizeStateVersionForClaim(ctx, sv, fence, commit); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("invalid audit = %v", err)
	}
	sv.Sealed = false
	commit.Now = sv.FinalizedAt
	if err = store.FinalizeStateVersionForClaim(ctx, sv, fence, commit); !errors.Is(err, workspace.ErrSealedContent) {
		t.Fatalf("unsealed = %v", err)
	}
	stored, err := store.GetStateVersion(ctx, sv.ID)
	if err != nil || stored.Status != workspace.StatusPending {
		t.Fatalf("version status = %s, error %v", stored.Status, err)
	}
}

func checkMergedSealing(t *testing.T, env sealedTestEnv, id string) {
	t.Helper()
	assertUploadedBlobSealed(t, env, id, "sensitive-test-")
	for i, name := range []string{"a", "b"} {
		req := authenticatedGet(t, "/api/v2/state-versions/"+id+"/resources/aws_instance."+name)
		req.Header.Set("Authorization", "Bearer token-a")
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "sensitive-test-") {
			t.Fatalf("unsafe or unavailable resource %s, status %d", name, rec.Code)
		}
		var doc detailTestDoc
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Data.Attributes.Instances) != 1 {
			t.Fatalf("invalid detail for %s", name)
		}
		checkDetailMarkerPath(
			t,
			doc.Data.Attributes.Instances[0].Attributes,
			"input",
			fmt.Sprintf("/resources/%d/instances/0/attributes/input", i),
		)
	}
}

func checkDeniedUpload(t *testing.T, records *testAudit, subject, job, version string) {
	t.Helper()
	listing, err := records.List(t.Context(), "acme", audit.Page{})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Subject == subject && e.JobID == job && e.Version == version && e.Reason != "" &&
			e.Action == string(identity.ActionUnitWrite) && e.Outcome == audit.OutcomeDenied {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("got %d refusal records for %s", count, subject)
	}
}

func checkEndedClaim(
	t *testing.T,
	registry *workspace.ClaimRegistry,
	fence namespace.Fence,
	svc *workspace.Service,
	id workspace.ID,
	send func(),
) {
	t.Helper()
	before, err := svc.Current(t.Context(), id)
	if err != nil || before.Serial != 5 {
		t.Fatal("missing first merge")
	}
	if n, err := registry.ReleaseByJob(
		t.Context(),
		fence,
		"job-a",
		before.CreatedAt.Add(time.Second),
	); err != nil ||
		n != 1 {
		t.Fatalf("release = %d, %v", n, err)
	}
	send()
	after, err := svc.Current(t.Context(), id)
	if err != nil || after.ID != before.ID {
		t.Fatal("ended claim changed state")
	}
}
