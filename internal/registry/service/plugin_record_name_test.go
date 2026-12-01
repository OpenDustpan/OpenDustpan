package service_test

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// TestPluginResolve_InvalidRecordNameRefused sends a valid request for acme to
// a service whose namespace store answers with a record whose name fails
// Address.Validate, as a faulty store or a row from another version would. The
// request passes the first allowlist check, which reads the name of the
// request, not of the record. The second check, on the address with the name
// of the record, refuses the resolve with ErrNotFound before any read of the
// release store. It fails when that second check is removed: the release store
// is then read. The refusal writes one denied entry in the installation scope
// that holds no text of the record name.
func TestPluginResolve_InvalidRecordNameRefused(t *testing.T) {
	t.Parallel()

	const badName = namespace.Name("Not A Namespace")

	addr := registry.Address{Namespace: badName, Kind: registry.KindPlugin, Name: dlName, System: ""}
	if addr.Validate() == nil {
		t.Fatalf("the address with the namespace %q is valid, want it refused", badName)
	}

	e := dlNew(t, nil)
	reads := new(atomic.Int32)
	ns := nsStub{acme: namespaceOf(badName, namespace.NewID(), e.now)}

	cfg := configAudit(e.store.memStore, e.blobs, ns, e.now, auditSinks{
		aud: e.aud, logger: slog.New(slog.DiscardHandler), onFail: func() {},
	})
	cfg.Namespaces = dlNamespaces{nsStub: ns, reads: reads}
	cfg.Store = e.store

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	ref, err := svc.ResolvePluginArchive(context.Background(), e.caller, dlRequest(acme))
	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("resolve = %v, want ErrNotFound", err)
	}

	if ref.Request() != noRequest() {
		t.Fatalf("resolve gave a reference: %+v", ref)
	}

	if n := reads.Load(); n != 1 {
		t.Fatalf("namespace reads = %d, want 1: the request did not reach the second check", n)
	}

	if n := e.store.gets.Load(); n != 0 {
		t.Fatalf("release store reads = %d, want 0", n)
	}

	// The refusal writes one denied read entry in the installation scope. The
	// record is untrusted input, so no field of the entry holds its name.
	if n := len(dlEntries(e)); n != 0 {
		t.Fatalf("entries in a namespace = %d, want 0", n)
	}

	entries := e.aud.serverEntries()
	if len(entries) != 1 {
		t.Fatalf("entries in the installation scope = %d (%+v), want 1", len(entries), entries)
	}

	dlCheckDenied(t, entries[0], "invalid-request", badName.String())

	if entries[0].Namespace != audit.ServerScope || entries[0].Object != audit.ServerScope.String() {
		t.Fatalf("entry = %+v, want an installation-scope entry", entries[0])
	}
}
