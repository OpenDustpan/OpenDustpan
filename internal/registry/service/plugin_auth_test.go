package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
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
// of the download: the caller check, the boundary check of the request, and the
// scope of every read to the namespace of the request. The grant of a caller is
// checked by the adapter before the service runs; these tests send the hostile
// input straight to the service, as if that check had failed.
func TestPluginDownload_AuthAndIsolation(t *testing.T) {
	t.Parallel()

	t.Run("guard: the caller check refuses a caller with no subject", testPluginCallerCheck)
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

	// No store read, and no entry: an entry needs a subject.
	if n := e.store.gets.Load(); n != 0 {
		t.Fatalf("store reads = %d, want 0", n)
	}

	if n := len(dlEntries(e)); n != 0 {
		t.Fatalf("entries = %d, want 0", n)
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

	if len(en.Changes) != 0 || en.Version != "" {
		t.Fatalf("entry of a hostile request holds request fields: %+v", en)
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

	// A name that is not a namespace names no audit scope, so no entry exists.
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
