package pulumi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/baseurl"
	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/registry"
)

// okLookup answers each lookup with a package.
type okLookup struct{}

func (okLookup) ListPluginPackages(
	context.Context, *service.Caller, service.PluginPackageList,
) (service.PluginPackagePage, error) {
	return service.PluginPackagePage{Packages: nil, Next: ""}, nil
}

func (okLookup) ResolvePluginPackage(
	_ context.Context, _ *service.Caller, req service.PluginPackageRequest,
) (service.PluginPackage, error) {
	return service.PluginPackage{
		Namespace: req.Namespace, Name: req.Name, Version: "1.0.0", PublishedAt: time.Time{},
		URL: pluginurl.URL{Token: fakeSigned, KeyID: "sk-x", IssuanceID: "i", ExpiresAt: time.Time{}},
	}, nil
}

// errNoCaller reports a lookup with no caller.
var errNoCaller = errors.New("no caller")

// errStoreHost is an error of a store that names a host.
var errStoreHost = errors.New("the store failed at host db-1")

// fakeSigned is the signed path part of the answers of the fake lookups.
// It is no credential.
const fakeSigned = "pu1.sk-x.p.m"

// recordingLookup records each request and answers with pkg or err.
type recordingLookup struct {
	mu    sync.Mutex
	calls []service.PluginPackageRequest
	pkg   service.PluginPackage
	err   error

	lists []service.PluginPackageList
	page  service.PluginPackagePage
}

func (l *recordingLookup) ListPluginPackages(
	_ context.Context, c *service.Caller, req service.PluginPackageList,
) (service.PluginPackagePage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if c == nil || c.Principal.Subject == "" {
		return service.PluginPackagePage{Packages: nil, Next: ""}, errNoCaller
	}

	l.lists = append(l.lists, req)

	return l.page, l.err
}

func (l *recordingLookup) ResolvePluginPackage(
	_ context.Context, c *service.Caller, req service.PluginPackageRequest,
) (service.PluginPackage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if c == nil || c.Principal.Subject == "" {
		var none service.PluginPackage

		return none, errNoCaller
	}

	l.calls = append(l.calls, req)

	return l.pkg, l.err
}

// newRecordingLookup returns a lookup that answers err.
func newRecordingLookup(err error) *recordingLookup {
	var pkg service.PluginPackage

	return &recordingLookup{
		mu: sync.Mutex{}, calls: nil, pkg: pkg, err: err, lists: nil,
		page: service.PluginPackagePage{Packages: nil, Next: ""},
	}
}

func (l *recordingLookup) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return len(l.calls)
}

func registryGet(t *testing.T, l *recordingLookup, target, token string) *httptest.ResponseRecorder {
	t.Helper()

	base, err := baseurl.Parse("https://dustpan.example.com")
	if err != nil {
		t.Fatal(err)
	}

	h := newTestHandlerWith(t, base, tokenAuthenticator{}, headerAllowAllAuthorizer{}, l)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	if token != "" {
		req.Header.Set("Authorization", "token "+token)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

const packagePath = "/api/registry/packages/private/acme/payments/versions/"

func TestRegistryPackage_Answer(t *testing.T) {
	t.Parallel()

	expires := time.Date(2026, 12, 16, 10, 5, 0, 0, time.UTC)
	l := newRecordingLookup(nil)
	l.pkg = service.PluginPackage{
		Namespace: "acme", Name: "payments", Version: "1.0.0",
		PublishedAt: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC),
		URL:         pluginurl.URL{Token: fakeSigned, KeyID: "sk-x", IssuanceID: "i", ExpiresAt: expires},
	}

	rec := registryGet(t, l, packagePath+"1.0.0", "test-token")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("lookup = %d %s", rec.Code, rec.Body.String())
	}

	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}

	want := map[string]any{
		"name": "payments", "publisher": "acme", "source": "private", "version": "1.0.0", "isFeatured": false,
		"packageStatus": "ga", "readmeURL": "", "schemaURL": "",
		"pluginDownloadURL":          "https://dustpan.example.com/api/dustpan/v1/plugin-downloads/pu1.sk-x.p.m",
		"pluginDownloadURLExpiresAt": "2026-12-16T10:05:00Z", "createdAt": "2026-12-16T09:00:00Z",
		"visibility": "private",
	}

	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}

	if len(got) != len(want) {
		t.Errorf("answer has %d fields, want %d", len(got), len(want))
	}

	// latest goes to the service as it is.
	registryGet(t, l, packagePath+"latest", "test-token")

	if l.count() != 2 || l.calls[1].Version != service.LatestVersion {
		t.Fatalf("calls = %+v", l.calls)
	}
}

func TestRegistryPackage_HostileInput(t *testing.T) {
	t.Parallel()

	for _, target := range []string{
		"/api/registry/packages/pulumi/acme/payments/versions/1.0.0",
		"/api/registry/packages/private/ACME/payments/versions/1.0.0",
		"/api/registry/packages/private/acme/Payments/versions/1.0.0",
		"/api/registry/packages/private/acme/pay_ments/versions/1.0.0",
		"/api/registry/packages/private/%2e%2e/payments/versions/1.0.0",
		"/api/registry/packages/private/acme/" + strings.Repeat("a", 65) + "/versions/1.0.0",
		"/api/registry/packages/private/acme/payments/versions/1.0.0+build",
		"/api/registry/packages/private/acme/payments/versions/%00",
		"/api/registry/packages/private/acme/payments/versions/" + strings.Repeat("1", 70),
		"/api/registry/packages/private/acme/%3Cscript%3E/versions/1.0.0",
	} {
		l := newRecordingLookup(nil)

		rec := registryGet(t, l, target, "test-token")
		if rec.Code != http.StatusNotFound || l.count() != 0 ||
			strings.Contains(rec.Body.String(), "<script>") {
			t.Errorf("%s = %d %s with %d calls, want 404 and no call", target, rec.Code, rec.Body.String(), l.count())
		}
	}

	// No credential: 401 and no call.
	l := newRecordingLookup(nil)
	if rec := registryGet(t, l, packagePath+"1.0.0", ""); rec.Code != http.StatusUnauthorized || l.count() != 0 {
		t.Fatalf("no token = %d with %d calls, want 401", rec.Code, l.count())
	}
}

func TestRegistryPackage_ServiceErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err  error
		want int
		text string
	}{
		{registry.ErrNotFound, http.StatusNotFound, "plugin acme/payments version 1.0.0 not found"},
		{service.ErrNoSigner, http.StatusServiceUnavailable, "secret.key-not-configured"},
		{pluginurl.ErrUnavailable, http.StatusServiceUnavailable, "secret.key-not-configured"},
		{errStoreHost, http.StatusInternalServerError, "internal error"},
	} {
		rec := registryGet(t, newRecordingLookup(tc.err), packagePath+"1.0.0", "test-token")
		if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.text) ||
			strings.Contains(rec.Body.String(), "pluginDownloadURL") || strings.Contains(rec.Body.String(), "db-1") {
			t.Errorf("%v = %d %s, want %d", tc.err, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

const listPath = "/api/registry/packages"

func TestRegistryPackages_Answer(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	pkg := service.PluginPackage{
		Namespace: "acme", Name: "payments", Version: "1.0.0", PublishedAt: at,
		URL: pluginurl.URL{Token: fakeSigned, KeyID: "sk-x", IssuanceID: "i", ExpiresAt: at.Add(5 * time.Minute)},
	}
	other := pkg
	other.Namespace = "beta"

	l := newRecordingLookup(nil)
	l.page = service.PluginPackagePage{Packages: []service.PluginPackage{pkg, other}, Next: "beta"}

	rec := registryGet(t, l, listPath+"?limit=2&name=payments&continuationToken=aaa", "test-token")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}

	var got struct {
		Packages          []map[string]any `json:"packages"`
		ContinuationToken string           `json:"continuationToken"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}

	if len(got.Packages) != 2 || got.Packages[0]["publisher"] != "acme" || got.Packages[1]["publisher"] != "beta" ||
		got.Packages[1]["pluginDownloadURL"] != "https://dustpan.example.com/api/dustpan/v1/plugin-downloads/"+fakeSigned ||
		got.ContinuationToken != "beta" {
		t.Fatalf("answer = %+v", got)
	}

	if want := (service.PluginPackageList{Name: "payments", After: "aaa", Limit: 2}); l.lists[0] != want {
		t.Fatalf("request = %+v, want %+v", l.lists[0], want)
	}
}

// TestRegistryPackages_Empty proves that the last page has no token, and that
// an empty list is an empty array.
func TestRegistryPackages_Empty(t *testing.T) {
	t.Parallel()

	l := newRecordingLookup(nil)
	l.page = service.PluginPackagePage{Packages: nil, Next: ""}

	rec := registryGet(t, l, listPath+"?name=payments", "test-token")
	if body := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || body != `{"packages":[]}` {
		t.Fatalf("empty list = %d %s", rec.Code, body)
	}

	if l.lists[0].Limit != service.MaxPluginPackages {
		t.Fatalf("default limit = %d, want %d", l.lists[0].Limit, service.MaxPluginPackages)
	}
}

// TestRegistryPackages_HostileInput sends each query outside the allowlists.
// The answer is 400, it holds no value of the query, and the service gets no
// call.
func TestRegistryPackages_HostileInput(t *testing.T) {
	t.Parallel()

	l := newRecordingLookup(nil)

	for _, query := range []string{
		"", "?limit=1", "?name=", "?name=Payments", "?name=..%2Fx", "?name=%00", "?name=%3Cscript%3E",
		"?name=" + strings.Repeat("a", 65), "?name=payments&name=ledger", "?name=payments&bad=%zz",
		"?name=payments&limit=0", "?name=payments&limit=500", "?name=payments&limit=-1", "?name=payments&limit=",
		"?name=payments&limit=%2B5", "?name=payments&limit=05", "?name=payments&limit=1&limit=2",
		"?name=payments&limit=99999999999999999999", "?name=payments&continuationToken=",
		"?name=payments&continuationToken=..%2Fx", "?name=payments&continuationToken=a&continuationToken=b",
	} {
		rec := registryGet(t, l, listPath+query, "test-token")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "registry.invalid") ||
			strings.Contains(rec.Body.String(), "script") {
			t.Errorf("%q = %d %s, want 400 registry.invalid", query, rec.Code, rec.Body.String())
		}
	}

	if len(l.lists) != 0 {
		t.Fatalf("the service got %d calls, want 0", len(l.lists))
	}
}

func TestRegistryPackages_Refusals(t *testing.T) {
	t.Parallel()

	rec := registryGet(t, newRecordingLookup(nil), listPath+"?name=payments", "")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("list with no token = %d, want 401", rec.Code)
	}

	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{registry.ErrInvalid, http.StatusBadRequest, "registry.invalid"},
		{service.ErrNoSigner, http.StatusServiceUnavailable, "secret.key-not-configured"},
		{pluginurl.ErrUnavailable, http.StatusServiceUnavailable, "secret.key-not-configured"},
		{registry.ErrAuthorizeFailed, http.StatusInternalServerError, "server.internal"},
	} {
		rec := registryGet(t, newRecordingLookup(tc.err), listPath+"?name=payments", "test-token")
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("%v = %d %s, want %d %s", tc.err, rec.Code, rec.Body.String(), tc.status, tc.code)
		}
	}
}
