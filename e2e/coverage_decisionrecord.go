//go:build e2e

package e2e

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/api/decisionrecord"
	"opendustpan.org/opendustpan/internal/gatepasssvc"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

type coverageDecisionRecords struct{}

func (coverageDecisionRecords) Get(context.Context, namespace.Name, gate.RecordID) (gate.Record, error) {
	return gate.Record{}, gate.ErrNotFound
}

type coverageDecisionPasses struct{}

func (coverageDecisionPasses) Issue(context.Context, *gatepasssvc.Request) (gatepasssvc.Issued, error) {
	return gatepasssvc.Issued{}, gate.ErrNotFound
}

// coverageDecisionRecordRoutes returns the decision record adapter's route table.
func coverageDecisionRecordRoutes(tb testing.TB, namespaces *namespace.Service) []RouteRef {
	tb.Helper()

	handler, err := decisionrecord.NewHandler(decisionrecord.Config{
		Namespaces:     namespaces,
		Records:        coverageDecisionRecords{},
		Passes:         coverageDecisionPasses{},
		Authenticator:  coverageAuthenticator{},
		Authorizer:     coverageAuthorizer{},
		AddressGate:    nil,
		Audit:          coverageAuditStore{},
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		Sessions:       nil,
		Idempotency:    nil,
		Logger:         slog.New(slog.DiscardHandler),
	})
	if err != nil {
		tb.Fatalf("decision record handler: %v", err)
	}

	routes := handler.Routes()
	out := make([]RouteRef, 0, len(routes))
	for _, route := range routes {
		out = append(out, RouteRef{Method: route.Method, Path: route.Path})
	}

	return out
}

func decisionRecordAllowEntries() []AllowEntry {
	const namespacePath = "/api/dustpan/v1/namespaces/{namespace}/decision-records/{id}"

	return []AllowEntry{
		{
			Method:       http.MethodGet,
			Path:         namespacePath,
			CoveringTest: "TestE2EReadRouteDecisionRecordsDocsPage",
			Reason:       "The documented API call reads the namespace decision record directly.",
		},
		{
			Method:       http.MethodGet,
			Path:         "/api/dustpan/v1/decision-records/{id}",
			CoveringTest: "TestInstallationDecisionRecordRead",
			Reason:       "The decision record handler test reads the installation record directly.",
		},
		{
			Method:       http.MethodPost,
			Path:         namespacePath + "/break-glass",
			CoveringTest: "TestTofuHTTPBackend",
			Reason: "A person gets the pass in a console session. The test calls the route on each store, and the " +
				"OpenTofu CLI sends the pass.",
		},
	}
}
