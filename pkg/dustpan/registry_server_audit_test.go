package dustpan_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// namespaceAudit is the audit port of a namespace store, under its own name so
// that namespaceAuditStore can embed it next to namespace.Store.
type namespaceAudit interface{ audit.Store }

// namespaceAuditStore is a namespace store that keeps the audit entries of a
// namespace and no entries of the installation scope: embedding the two
// interfaces hides audit.ServerStore of the store under them.
type namespaceAuditStore struct {
	namespace.Store
	namespaceAudit
}

// TestRegistryService_NeedsServerAudit builds the registry service as the
// server does, over a namespace store that keeps no entries of the
// installation scope. The wiring refuses it with ErrMissingOption before
// service.New runs. It fails when the installation audit store check of the
// registry wiring is removed: service.New then refuses with an error that is
// not ErrMissingOption.
func TestRegistryService_NeedsServerAudit(t *testing.T) {
	t.Parallel()

	st, blobs, _ := requireServerPorts(t)

	err := dustpan.NewRegistryServiceForTest(
		dustpan.WithNamespaceStore(namespaceAuditStore{Store: st, namespaceAudit: st}),
		dustpan.WithRegistry(st.Registry(), st.RegistryKeys()),
		dustpan.WithBlobStore(blobs),
		dustpan.WithAuthorizer(identity.AdminOnly{}),
	)
	if !errors.Is(err, dustpan.ErrMissingOption) {
		t.Fatalf("registry service over a store with no installation audit entries = %v, want ErrMissingOption", err)
	}

	if !strings.Contains(err.Error(), "installation audit entries") {
		t.Fatalf("error = %q, want it to name the installation audit entries", err)
	}
}

// TestRegistryProtocol_NeedsSessionKeys builds the registry protocol with a
// registry store and no session key ring. The wiring refuses it with
// ErrMissingOption: with no ring the server cannot sign a file URL that each
// instance verifies. It fails when the ring check is removed.
func TestRegistryProtocol_NeedsSessionKeys(t *testing.T) {
	t.Parallel()

	st, blobs, _ := requireServerPorts(t)

	err := dustpan.NewRegistryProtocolForTest(
		"https://registry.example.com", nil,
		dustpan.WithNamespaceStore(st),
		dustpan.WithRegistry(st.Registry(), st.RegistryKeys()),
		dustpan.WithBlobStore(blobs),
		dustpan.WithAuthorizer(identity.AdminOnly{}),
	)
	if !errors.Is(err, dustpan.ErrMissingOption) || !strings.Contains(err.Error(), "session key ring") {
		t.Fatalf("registry protocol with no session key ring = %v, want ErrMissingOption", err)
	}
}

// TestRegistryProtocol_NeedsIssuerStore builds the registry protocol with a
// session key ring and no issuer store. The wiring refuses it with
// ErrMissingOption: the issuer store finds the namespace of an address that
// holds an ID. It fails when the check of the issuer store is removed.
func TestRegistryProtocol_NeedsIssuerStore(t *testing.T) {
	t.Parallel()

	st, blobs, _ := requireServerPorts(t)

	err := dustpan.NewRegistryProtocolForTest(
		"https://registry.example.com", sessionkeytest.NewRingHarness(t).Ring,
		dustpan.WithNamespaceStore(st),
		dustpan.WithRegistry(st.Registry(), st.RegistryKeys()),
		dustpan.WithBlobStore(blobs),
		dustpan.WithAuthorizer(identity.AdminOnly{}),
	)
	if err == nil || !errors.Is(err, dustpan.ErrMissingOption) || !strings.Contains(err.Error(), "issuer store") {
		t.Fatalf("registry protocol with no issuer store = %v, want ErrMissingOption", err)
	}
}
