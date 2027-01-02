package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/identity/identitytest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errUnexpectedChangeOrderDenial = errors.New("unexpected denial append")

type changeOrderScheduleNamespaces struct{}

func (changeOrderScheduleNamespaces) List(context.Context) ([]namespace.Namespace, error) {
	return nil, nil
}

type changeOrderScheduleDenials struct{}

func (changeOrderScheduleDenials) Append(
	context.Context, namespace.Fence, audit.Entry,
) (audit.Entry, error) {
	return audit.Entry{}, errUnexpectedChangeOrderDenial
}

func newChangeOrderScheduleExpirer(t *testing.T) *changeordersvc.Expirer {
	t.Helper()

	who := identity.Principal{
		Subject: "housekeeping:changeorder-expiry", DisplayName: "housekeeping:changeorder-expiry",
		Admin: false, TokenID: "", TokenExpiresAt: time.Time{}, TemporaryAdministrator: false,
		TemporaryExpiresAt: time.Time{}, Kind: identity.KindService, Credential: identity.CredentialServer, JobID: "",
	}
	s, err := changeordersvc.NewExpirer(changeordersvc.ExpirerConfig{
		Store: struct{ changeorder.Store }{Store: nil}, Namespaces: changeOrderScheduleNamespaces{},
		Entries: changeOrderScheduleDenials{}, Housekeeping: who,
		Authorizer: identitytest.NewPolicyAuthorizer(who.Subject, nil),
		Now:        func() time.Time { return time.Unix(0, 0).UTC() }, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewExpirer: %v", err)
	}

	return s
}

func TestChangeOrderReconcileSchedule(t *testing.T) {
	t.Parallel()

	srv := testServer(nil, "a")
	checkChangeOrderScheduleDisabled(t, srv)

	srv.changeOrderExpirer = newChangeOrderScheduleExpirer(t)
	checkChangeOrderScheduleSpecs(t, srv)
	checkChangeOrderReconcileKindSpec(t, srv)

	if !slicesContainsSchedule(srv.jobSchedules(), changeordersvc.ReconcileName) {
		t.Fatal("jobSchedules omits changeorder.reconcile")
	}
	if !slicesContainsKind(srv.jobKinds(), durable.Kind(changeordersvc.ReconcileName)) {
		t.Fatal("jobKinds omits changeorder.reconcile")
	}
}

func checkChangeOrderScheduleDisabled(t *testing.T, srv *Server) {
	t.Helper()

	if specs := srv.changeOrderSchedule(); len(specs) != 0 {
		t.Fatalf("schedules without an expirer = %+v, want none", specs)
	}
	if kinds := srv.changeOrderReconcileKind(); len(kinds) != 0 {
		t.Fatalf("kinds without an expirer = %+v, want none", kinds)
	}
}

func checkChangeOrderScheduleSpecs(t *testing.T, srv *Server) {
	t.Helper()

	specs := srv.changeOrderSchedule()
	if len(specs) != 1 || specs[0].Name != changeordersvc.ReconcileName ||
		specs[0].Kind != durable.Kind(changeordersvc.ReconcileName) ||
		specs[0].Version != changeordersvc.ReconcileVersion || specs[0].Interval != time.Hour {
		t.Fatalf("schedules = %+v, want changeorder.reconcile every hour", specs)
	}
}

func checkChangeOrderReconcileKindSpec(t *testing.T, srv *Server) {
	t.Helper()

	kinds := srv.changeOrderReconcileKind()
	if len(kinds) != 1 || kinds[0].Kind != durable.Kind(changeordersvc.ReconcileName) ||
		kinds[0].Version != changeordersvc.ReconcileVersion || kinds[0].MinVersion != changeordersvc.ReconcileVersion ||
		len(kinds[0].Steps) != 1 || kinds[0].Steps[0].Name != jobStepName {
		t.Fatalf("kinds = %+v, want one run step", kinds)
	}
}

func TestChangeOrderReconcileStep(t *testing.T) {
	t.Parallel()

	srv := testServer(nil, "a")
	srv.changeOrderExpirer = newChangeOrderScheduleExpirer(t)
	kinds := srv.changeOrderReconcileKind()
	var stepContext durable.StepContext
	out, err := kinds[0].Steps[0].Run(t.Context(), stepContext)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if string(out) != `{"expired":0,"kept":0,"denied":0,"failed":0}` {
		t.Fatalf("output = %s, want the empty result", out)
	}
}

func slicesContainsSchedule(specs []durable.ScheduleSpec, name string) bool {
	for _, spec := range specs {
		if spec.Name == name {
			return true
		}
	}

	return false
}

func slicesContainsKind(kinds []durable.KindSpec, kind durable.Kind) bool {
	for _, candidate := range kinds {
		if candidate.Kind == kind {
			return true
		}
	}

	return false
}
