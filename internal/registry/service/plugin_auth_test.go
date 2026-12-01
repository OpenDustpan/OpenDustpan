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
	t.Run("guard: the stored namespace name check refuses an invalid name", testPluginStoredNameInvalid)
	t.Run("guard: a denied read writes no text of the stored namespace name", testPluginDeniedStoredName)
}

// badNameNamespaces is a namespace store that returns a record whose name is
// not a valid namespace name, as a damaged row might.
type badNameNamespaces struct{ name namespace.Name }

func (b badNameNamespaces) GetNamespace(_ context.Context, _ namespace.Name) (namespace.Namespace, error) {
	return namespaceOf(b.name, namespace.NewID(), fixtureNow()), nil
}

// testPluginStoredNameInvalid sends a valid request to a store that answers
// with an invalid name. The first boundary check passes. Only the check of
// the stored name stops the read.
func testPluginStoredNameInvalid(t *testing.T) {
	t.Parallel()

	e := dlNewNamespaces(t, nil, testAuthz{deny: nil}, badNameNamespaces{name: "ACME"})
	dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

	_, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, dlRequest(acme))
	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("resolve = %v, want ErrNotFound", err)
	}

	if n := e.store.gets.Load(); n != 0 {
		t.Fatalf("store reads = %d, want 0", n)
	}

	if n := len(dlEntries(e)); n != 0 {
		t.Fatalf("entries in a namespace = %d, want 0", n)
	}

	entries := e.aud.serverEntries()
	if len(entries) != 1 {
		t.Fatalf("entries in the installation scope = %d (%+v), want 1", len(entries), entries)
	}

	dlCheckDenied(t, entries[0], "invalid-request", "ACME")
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

	en := serverOnlyEntry(t, e)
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
// refuses it before any store read (the namespace store and the release store),
// with one denied entry in the installation scope that holds no field of the
// request, and no entry in the namespace.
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

	if n := e.nsReads.Load(); n != 0 {
		t.Fatalf("namespace store reads = %d, want 0", n)
	}

	if n := e.store.gets.Load(); n != 0 {
		t.Fatalf("store reads = %d, want 0", n)
	}

	if got := dlEntries(e); len(got) != 0 {
		t.Fatalf("entries in the namespace = %d (%+v), want 0", len(got), got)
	}

	// The entry names the fixed reason and holds none of the hostile text.
	got := e.aud.serverEntries()
	if len(got) != 1 {
		t.Fatalf("entries in the installation scope = %d (%+v), want 1", len(got), got)
	}

	en := got[0]
	dlCheckDenied(t, en, "invalid-request", tt.text)

	if en.Namespace != audit.ServerScope || en.Version != "" || len(en.Changes) != 0 {
		t.Fatalf("entry = %+v, want an installation-scope entry with no field of the request", en)
	}

	if strings.Contains(err.Error(), tt.text) && tt.text != "" {
		t.Fatalf("the error reflects the hostile text: %v", err)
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

// testPluginDeniedStoredName sends a valid request from a caller without the
// read action to a store that answers with another name. The refusal of an
// invalid stored name comes before the authorizer. A valid name of another
// namespace reaches the authorizer, and the entry of the denied read names the
// namespace of the request. No entry holds the stored name.
func testPluginDeniedStoredName(t *testing.T) {
	t.Parallel()

	// The stored names that a namespace store returns for the request namespace
	// acme: two names that are not valid, and a valid name that is not the name
	// of the request. The reason is the reason of the entry that each row writes.
	rows := []struct{ name, reason string }{
		{"ACME", "invalid-request"},
		{"Not A Namespace", "invalid-request"},
		{"beta", "read-denied"},
	}

	for _, row := range rows {
		store := badNameNamespaces{name: namespace.Name(row.name)}
		e := dlNewNamespaces(t, nil, testAuthz{deny: map[string]bool{subject: true}}, store)

		_, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, dlRequest(acme))
		if !errors.Is(err, registry.ErrNotFound) {
			t.Fatalf("resolve with the stored name %q = %v, want ErrNotFound", row.name, err)
		}

		if n := len(dlEntries(e)); n != 0 {
			t.Fatalf("stored name %q: entries in a namespace = %d, want 0", row.name, n)
		}

		entries := e.aud.serverEntries()
		if len(entries) != 1 {
			t.Fatalf("stored name %q: installation-scope entries = %d (%+v), want 1", row.name, len(entries), entries)
		}

		en := entries[0]
		if en.Outcome != audit.OutcomeDenied || en.Reason != row.reason {
			t.Fatalf("stored name %q: entry = %q %q, want denied %q", row.name, en.Outcome, en.Reason, row.reason)
		}

		if strings.Contains(fmt.Sprintf("%+v", en), row.name) {
			t.Fatalf("stored name %q: the entry holds the stored name: %+v", row.name, en)
		}
	}
}
