package service_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/blob"
)

// TestNew_RefusesMissingServerAudit checks that the service needs the
// installation-scope audit port: without it a refusal that names no namespace
// would have no entry. It fails when the port is not required.
func TestNew_RefusesMissingServerAudit(t *testing.T) {
	t.Parallel()

	cfg := config(newMemStore(), struct{ blob.Store }{nil}, nsStub{}, fixtureNow())

	if _, err := service.New(cfg); err != nil {
		t.Fatalf("new with a server audit = %v, want nil", err)
	}

	cfg.ServerAudit = nil

	if _, err := service.New(cfg); !errors.Is(err, service.ErrMissingDependency) {
		t.Fatalf("new without a server audit = %v, want ErrMissingDependency", err)
	}
}

// TestNew_RefusesMissingAuthorizer checks that the service needs an authorizer:
// without it a read or a publish would have no check of the action. It fails
// when the port is not required.
func TestNew_RefusesMissingAuthorizer(t *testing.T) {
	t.Parallel()

	cfg := config(newMemStore(), struct{ blob.Store }{nil}, nsStub{}, fixtureNow())
	cfg.Authorizer = nil

	if _, err := service.New(cfg); !errors.Is(err, service.ErrMissingDependency) {
		t.Fatalf("new without an authorizer = %v, want ErrMissingDependency", err)
	}
}
