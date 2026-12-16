package access_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

type grantCapture struct {
	access.Store

	ordinary, recorded []access.Grant
}

func (c *grantCapture) CreateNamespaceWithGrants(
	_ context.Context,
	_ namespace.Namespace,
	grants []access.Grant,
	_ *access.NamespaceDefault,
	_ audit.Entry,
) error {
	c.ordinary = grants
	return nil
}

func (c *grantCapture) CreateNamespaceWithGrantsRecording(
	_ context.Context,
	_ namespace.Namespace,
	initial access.NamespaceGrants,
	_ audit.Entry,
	rec audit.Conditional,
) error {
	if rec.Differs == nil {
		return audit.ErrInvalidEntry
	}
	c.recorded = initial.Grants
	return nil
}

func TestCreateNamespaceRecording(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	creator := f.person(t, "account")
	ns := housekeepingNamespace("gamma")
	c := &grantCapture{Store: f.store, ordinary: nil, recorded: nil}
	cfg := access.ServiceConfig{
		Store:      c,
		Directory:  f.store,
		Namespaces: f.store,
		Authorizer: f.authz,
		Reach: access.ReachConfig{
			Grants:      f.store,
			Roles:       f.store,
			Callers:     f.store,
			Principals:  f.store,
			Collections: f.units,
			Units:       f.store,
			Settings:    nil,
			Now:         nil,
		},
		Now:             func() time.Time { return ns.CreatedAt },
		NewID:           func(prefix string) string { return prefix + "fixed" },
		BootstrapAdmins: nil,
		Settings:        nil,
		LimitGroups:     nil,
	}
	svc, err := access.NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	opts := access.CreateOptions{DefaultPlacement: false}
	recording := access.RecordingOptions{
		Options: opts,
		Record:  audit.Conditional{Entry: testEntry(), Differs: func(audit.Entry, bool) bool { return true }},
	}
	if _, err = svc.CreateNamespace(t.Context(), testEntry(), creator, ns, opts); err != nil {
		t.Fatal(err)
	}
	_, err = svc.CreateNamespaceRecording(t.Context(), testEntry(), creator, ns, recording)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.ordinary) < 2 || !reflect.DeepEqual(c.ordinary, c.recorded) {
		t.Fatalf("ordinary grants %v, recorded grants %v", c.ordinary, c.recorded)
	}
	cfg.Store = struct{ access.Store }{Store: c}
	svc, err = access.NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.CreateNamespaceRecording(t.Context(), testEntry(), creator, ns, recording)
	if !errors.Is(err, access.ErrRecordingUnsupported) {
		t.Fatalf("unsupported create: %v", err)
	}
}
