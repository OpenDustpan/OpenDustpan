package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/blob/blobfault"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// noRequest returns the request of a reference that names nothing.
func noRequest() service.PluginRequest {
	var none service.PluginRequest

	return none
}

// TestPluginDownload_AuthAndIsolation checks the guards of the service in front
// of the download: the caller check, the read check of the service, the
// boundary check of the request, and the scope of every read to the namespace
// of the request. The route checks the read action too; these tests send the
// hostile input straight to the service, as if that check had failed.
func TestPluginDownload_AuthAndIsolation(t *testing.T) {
	t.Parallel()

	t.Run("guard: the caller check refuses a caller with no subject", testPluginCallerCheck)
	t.Run("guard: the read check of resolve refuses a caller without the read action", testPluginResolveDenied)
	t.Run("guard: the read check of the stream refuses a caller without the read action", testPluginStreamDenied)
	t.Run("guard: an authorizer failure refuses the read", testPluginAuthorizerFails)
	t.Run("the service needs an authorizer", testPluginNeedsAuthorizer)
	t.Run("guard: the stream refuses a reference that Resolve did not make", testPluginForeignRef)
	t.Run("guard: the boundary check refuses a hostile request before any store read", testPluginHostileRequest)
	t.Run("guard: the boundary check refuses a hostile namespace name", testPluginHostileNamespace)
	t.Run("guard: every read is scoped to the namespace of the request", testPluginNamespaceScope)
	t.Run("a namespace that does not exist is not found", testPluginUnknownNamespace)
}

func testPluginCallerCheck(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

	for _, c := range []*service.Caller{nil, callerOf("")} {
		ref, err := e.svc.ResolvePluginArchive(context.Background(), c, dlRequest(acme))
		if !errors.Is(err, identity.ErrUnauthenticated) {
			t.Fatalf("resolve = %v, want ErrUnauthenticated", err)
		}

		if ref.Request() != noRequest() {
			t.Fatalf("resolve gave a reference: %+v", ref)
		}

		got, err := e.svc.StreamPluginArchive(context.Background(), c, ref)
		if !errors.Is(err, identity.ErrUnauthenticated) {
			t.Fatalf("stream = %v, want ErrUnauthenticated", err)
		}

		dlNoBytes(t, got)
	}

	// No store read, and no entry in a namespace. The entries of the refusal are
	// in the installation scope (TestPluginRead_EarlyRefusalsWriteAuditEntry).
	if n := e.store.gets.Load(); n != 0 {
		t.Fatalf("store reads = %d, want 0", n)
	}

	if n := len(dlEntries(e)); n != 0 {
		t.Fatalf("entries = %d, want 0", n)
	}
}

// intruder is the subject that the authorizer of the read tests denies.
const intruder = "user:eve"

// errPolicyStoreDown is the failure of an authorizer in these tests. Its text
// must never reach an audit entry.
var errPolicyStoreDown = errors.New("policy store is down at host pg-7")

// failingAuthz is an authorizer that fails with an error that is not a denial.
type failingAuthz struct{}

func (failingAuthz) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return errPolicyStoreDown
}

// dlCounted returns an environment whose service asks authz and reads the
// blob store through a wrapper that counts the calls.
func dlCounted(t *testing.T, authz service.Authorizer) (*dlEnv, *blobfault.Store) {
	t.Helper()

	var counted *blobfault.Store

	e := dlNewAuthz(t, func(inner blob.Store) blob.Store {
		s, err := blobfault.New(inner)
		if err != nil {
			t.Fatalf("blobfault: %v", err)
		}

		counted = s

		return s
	}, authz)

	if counted == nil {
		t.Fatal("the blob store wrapper was not called")
	}

	return e, counted
}

func testPluginResolveDenied(t *testing.T) {
	t.Parallel()

	e, counted := dlCounted(t, testAuthz{deny: map[string]bool{subject: true}})
	rel := dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

	ref, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, dlRequest(acme))
	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("resolve = %v, want ErrNotFound", err)
	}

	if ref.Request() != noRequest() {
		t.Fatalf("resolve gave a reference: %+v", ref)
	}

	if n := e.store.gets.Load(); n != 0 {
		t.Fatalf("store reads = %d, want 0", n)
	}

	if n := counted.Calls("Get"); n != 0 {
		t.Fatalf("blob reads = %d, want 0", n)
	}

	en := readDeniedServerEntry(t, e, subject)
	dlCheckDenied(t, en, "read-denied", rel.Archives[0].SHA256)

	if strings.Contains(fmt.Sprintf("%+v", en), rel.Archives[0].SHA256) {
		t.Fatalf("the entry of a denied read names the stored digest: %+v", en)
	}
}

// readDeniedServerEntry checks that a denied read wrote no entry in the audit
// log of the namespace and one entry in the installation scope, and returns
// that entry. The entry names the subject, the read action, the namespace as
// text, and the plugin and the platform of dlRequest.
func readDeniedServerEntry(t *testing.T, e *dlEnv, subj string) audit.Entry {
	t.Helper()

	if got := dlEntries(e); len(got) != 0 {
		t.Fatalf("entries in the namespace = %d (%+v), want 0", len(got), got)
	}

	got := e.aud.serverEntries()
	if len(got) != 1 {
		t.Fatalf("entries in the installation scope = %d (%+v), want 1", len(got), got)
	}

	en := got[0]
	if en.Namespace != audit.ServerScope || en.Outcome != audit.OutcomeDenied || en.Reason != "read-denied" ||
		en.Subject != subj || en.Action != string(identity.ActionRegistryRead) {
		t.Fatalf("entry = %+v, want a denied read of %s in the installation scope", en, subj)
	}

	req := dlRequest(acme)
	if dlChange(en, "registry.namespace") != acme.String() || dlChange(en, "registry.plugin") != req.Name ||
		dlChange(en, "registry.platform") != req.OS+"_"+req.Arch || len(en.Changes) != 3 {
		t.Fatalf("entry changes = %+v, want the namespace, the plugin and the platform only", en.Changes)
	}

	return en
}

func testPluginStreamDenied(t *testing.T) {
	t.Parallel()

	e, counted := dlCounted(t, testAuthz{deny: map[string]bool{intruder: true}})
	dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

	ref, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, dlRequest(acme))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	// Another caller, without the read action, uses the reference.
	got, err := e.svc.StreamPluginArchive(context.Background(), callerOf(intruder), ref)
	dlNoBytes(t, got)

	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("stream = %v, want ErrNotFound", err)
	}

	if n := counted.Calls("Get"); n != 0 {
		t.Fatalf("blob reads = %d, want 0", n)
	}

	readDeniedServerEntry(t, e, intruder)
}

func testPluginAuthorizerFails(t *testing.T) {
	t.Parallel()

	e, counted := dlCounted(t, failingAuthz{})
	dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

	ref, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, dlRequest(acme))
	if !errors.Is(err, registry.ErrAuthorizeFailed) || errors.Is(err, errPolicyStoreDown) ||
		strings.Contains(err.Error(), "pg-7") {
		t.Fatalf("resolve = %v, want registry.ErrAuthorizeFailed with no text of the cause", err)
	}

	if ref.Request() != noRequest() {
		t.Fatalf("resolve gave a reference: %+v", ref)
	}

	if n := e.store.gets.Load(); n != 0 {
		t.Fatalf("store reads = %d, want 0", n)
	}

	if n := counted.Calls("Get"); n != 0 {
		t.Fatalf("blob reads = %d, want 0", n)
	}

	en := dlOnlyEntry(t, e)
	if en.Outcome != audit.OutcomeFailure || en.Reason != "authorize-failed" ||
		strings.Contains(fmt.Sprintf("%+v", en), "pg-7") {
		t.Fatalf("entry = %+v", en)
	}
}

func testPluginNeedsAuthorizer(t *testing.T) {
	t.Parallel()

	cfg := config(newMemStore(), struct{ blob.Store }{nil}, nsStub{}, fixtureNow())
	cfg.Authorizer = nil

	if _, err := service.New(cfg); !errors.Is(err, service.ErrMissingDependency) {
		t.Fatalf("new without an authorizer = %v, want ErrMissingDependency", err)
	}
}

func testPluginForeignRef(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

	got, err := e.svc.StreamPluginArchive(context.Background(), e.caller, service.PluginRef{})
	dlNoBytes(t, got)

	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("stream of an empty reference = %v, want ErrNotFound", err)
	}
}

// hostileRequest is a request field set to a hostile value, and the text that
// must not reach the entry or the error.
type hostileRequest struct {
	name   string
	mutate func(*service.PluginRequest)
	text   string
}

func hostileRequests() []hostileRequest {
	long := strings.Repeat("a", 33)

	return []hostileRequest{
		{"upper case name", func(r *service.PluginRequest) { r.Name = "AwsExtra" }, "AwsExtra"},
		{"path in name", func(r *service.PluginRequest) { r.Name = "../secret" }, "secret"},
		{"slash in name", func(r *service.PluginRequest) { r.Name = "a/b" }, "a/b"},
		{"null byte in name", func(r *service.PluginRequest) { r.Name = "a\x00b" }, "a\x00b"},
		{"empty name", func(r *service.PluginRequest) { r.Name = "" }, ""},
		{"leading dash in name", func(r *service.PluginRequest) { r.Name = "-aws" }, "-aws"},
		{"path in version", func(r *service.PluginRequest) { r.Version = "../1.0.0" }, "../1.0.0"},
		{"null byte in version", func(r *service.PluginRequest) { r.Version = "1.0.0\x00" }, "1.0.0\x00"},
		{"separator in version", func(r *service.PluginRequest) { r.Version = "1.0.0/x" }, "1.0.0/x"},
		{"build metadata in version", func(r *service.PluginRequest) { r.Version = "1.0.0+evil" }, "evil"},
		{"empty version", func(r *service.PluginRequest) { r.Version = "" }, ""},
		{"upper case os", func(r *service.PluginRequest) { r.OS = "Linux" }, "Linux"},
		{"underscore in os", func(r *service.PluginRequest) { r.OS = "li_nux" }, "li_nux"},
		{"slash in os", func(r *service.PluginRequest) { r.OS = "linux/../x" }, "linux/../x"},
		{"empty os", func(r *service.PluginRequest) { r.OS = "" }, ""},
		{"long os", func(r *service.PluginRequest) { r.OS = long }, long},
		{"null byte in arch", func(r *service.PluginRequest) { r.Arch = "amd\x0064" }, "amd\x0064"},
		{"separator in arch", func(r *service.PluginRequest) { r.Arch = "amd64;rm" }, "amd64;rm"},
		{"empty arch", func(r *service.PluginRequest) { r.Arch = "" }, ""},
		{"long arch", func(r *service.PluginRequest) { r.Arch = long }, long},
	}
}

func testPluginHostileRequest(t *testing.T) {
	t.Parallel()

	for _, tt := range hostileRequests() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkHostileRequest(t, tt)
		})
	}
}

// checkHostileRequest sends the request of tt and checks that the service
// refuses it before any store read, with a denied entry that holds no field of
// the request.
func checkHostileRequest(t *testing.T, tt hostileRequest) {
	t.Helper()

	e := dlNew(t, nil)
	dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

	req := dlRequest(acme)
	tt.mutate(&req)

	ref, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, req)
	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("resolve = %v, want ErrNotFound", err)
	}

	if ref.Request() != noRequest() {
		t.Fatalf("resolve gave a reference: %+v", ref)
	}

	if n := e.store.gets.Load(); n != 0 {
		t.Fatalf("store reads = %d, want 0", n)
	}

	// The entry names the fixed reason and holds none of the hostile text.
	en := dlOnlyEntry(t, e)
	dlCheckDenied(t, en, "invalid-request", tt.text)

	checkRecordableFields(t, en, req)

	if strings.Contains(err.Error(), tt.text) && tt.text != "" {
		t.Fatalf("the error reflects the hostile text: %v", err)
	}
}

// checkRecordableFields checks that the entry of a refused request holds the
// fields of req that are the valid fields of dlRequest, and none of the fields
// that the test made hostile. One field of req is hostile; the others are valid.
func checkRecordableFields(t *testing.T, en audit.Entry, req service.PluginRequest) {
	t.Helper()

	base := dlRequest(acme)

	wantVersion := ""
	if req.Version == base.Version {
		wantVersion = base.Version
	}

	if en.Version != wantVersion {
		t.Fatalf("entry version = %q, want %q: %+v", en.Version, wantVersion, en)
	}

	got := map[string]string{}
	for _, c := range en.Changes {
		got[c.Key] = c.New
	}

	wantPlugin := ""
	if req.Name == base.Name {
		wantPlugin = base.Name
	}

	wantPlatform := ""
	if req.OS == base.OS && req.Arch == base.Arch {
		wantPlatform = base.OS + "_" + base.Arch
	}

	if got["registry.plugin"] != wantPlugin || got["registry.platform"] != wantPlatform || len(got) != len(en.Changes) {
		t.Fatalf("entry changes = %+v, want plugin %q and platform %q only", en.Changes, wantPlugin, wantPlatform)
	}
}

func testPluginHostileNamespace(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

	for _, ns := range []namespace.Name{"", "../beta", "ACME", "a b", "acme\x00"} {
		req := dlRequest(acme)
		req.Namespace = ns

		_, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, req)
		if !errors.Is(err, registry.ErrNotFound) {
			t.Fatalf("resolve in %q = %v, want ErrNotFound", ns, err)
		}
	}

	if n := e.store.gets.Load(); n != 0 {
		t.Fatalf("store reads = %d, want 0", n)
	}

	// A name that is not a namespace names no audit scope, so no entry is in a
	// namespace. The refusal is in the installation scope.
	if n := len(dlEntries(e)); n != 0 {
		t.Fatalf("entries = %d, want 0", n)
	}
}

func testPluginNamespaceScope(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	rel := dlSeed(t, e, registry.KindPlugin, []byte("secret bytes of acme"))

	got, err := dlOpen(t, e, dlRequest(beta))

	dlNoBytes(t, got)

	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("open in beta = %v, want ErrNotFound", err)
	}

	// The refusal names the namespace of the request and nothing of the stored release.
	en := dlOnlyEntry(t, e)
	dlCheckDenied(t, en, "not-found", rel.Archives[0].SHA256, "acme")

	if en.Namespace != beta {
		t.Fatalf("entry namespace = %q, want beta", en.Namespace)
	}

	if strings.Contains(err.Error(), "acme") || strings.Contains(err.Error(), rel.Archives[0].SHA256) {
		t.Fatalf("the error names the stored release: %v", err)
	}
}

func testPluginUnknownNamespace(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	req := dlRequest("nowhere")

	_, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, req)
	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("resolve = %v, want ErrNotFound", err)
	}

	if n := e.store.gets.Load(); n != 0 {
		t.Fatalf("store reads = %d, want 0", n)
	}
}
