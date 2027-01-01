//go:build e2e

package e2e

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/api/runnerpools"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// The runner adapter requires a session store that can check a handoff.
// The inventory reads only the route table.
type coverageHandoffs struct {
	runner.SessionStore
}

func (coverageHandoffs) CheckHandoffToken(context.Context, string, runner.SessionKind, time.Time) error {
	return runner.ErrNotFound
}

// coverageRunnerRoutes lists pool management without optional proxy settings.
// Only the join token routes belong to enrollment on the runner adapter.
func coverageRunnerRoutes(tb testing.TB, namespaces *namespace.Service) []RouteRef {
	tb.Helper()

	cfg := runnerpools.Config{
		Namespaces:     namespaces,
		Pools:          struct{ runner.PoolStore }{nil},
		Members:        struct{ runner.MemberStore }{nil},
		Authenticator:  coverageAuthenticator{},
		Authorizer:     coverageAuthorizer{},
		AddressGate:    nil,
		Audit:          coverageAuditStore{},
		OnAuditFailure: nil,
		DenialLimiter:  nil,
		Sessions:       nil,
		Logger:         slog.New(slog.DiscardHandler),
		ServerURL:      "unused",
		Idempotency:    nil,
		Now:            func() time.Time { return time.Unix(0, 0) },
		Proxies:        nil,
	}

	pools, err := runnerpools.NewHandler(cfg)
	if err != nil {
		tb.Fatalf("runner pool handler: %v", err)
	}

	api, err := runnerapi.NewHandler(coverageJoinConfig(&cfg))
	if err != nil {
		tb.Fatalf("runner handler: %v", err)
	}

	management := pools.Routes()
	out := make([]RouteRef, 0, len(management)+1)

	for i := range management {
		out = append(out, RouteRef{Method: management[i].Method, Path: management[i].Path})
	}

	routes := api.Routes()
	for i := range routes {
		if routes[i].Scope == runnerapi.ScopeJoinToken {
			out = append(out, RouteRef{Method: routes[i].Method, Path: routes[i].Path})
		}
	}

	return out
}

func coverageJoinConfig(cfg *runnerpools.Config) runnerapi.Config {
	return runnerapi.Config{
		Stopping:                   nil,
		Namespaces:                 cfg.Namespaces,
		Pools:                      cfg.Pools,
		Members:                    cfg.Members,
		Handoffs:                   coverageHandoffs{SessionStore: nil},
		Claimer:                    nil,
		Sweeps:                     nil,
		Operations:                 nil,
		Recorder:                   nil,
		Jobs:                       nil,
		JobBlocker:                 nil,
		JobTokens:                  nil,
		Starters:                   nil,
		Forges:                     nil,
		Unstored:                   nil,
		Authenticator:              cfg.Authenticator,
		Authorizer:                 cfg.Authorizer,
		Audit:                      cfg.Audit,
		OnAuditFailure:             nil,
		DenialLimiter:              nil,
		OnHandoffRefusalSuppressed: nil,
		Sessions:                   nil,
		Sources:                    nil,
		Logger:                     cfg.Logger,
		Release:                    runner.Release{Major: 0, Minor: 0, Patch: 0, Pre: ""},
		ServerURL:                  cfg.ServerURL,
		Now:                        cfg.Now,
		PollInterval:               0,
		Plans:                      nil,
		Artifacts:                  nil,
		Proxies:                    nil,
		Claims:                     nil,
		Profiles:                   nil,
	}
}

// TestPoolRoutes_NewPaths covers the operator calls.
// TestRunnerRefusesRevokedJoinAndRetiredKey covers signed join.
func runnerAllowEntries() []AllowEntry {
	const (
		pools  = "/api/dustpan/v1/namespaces/{namespace}/runner-pools"
		pool   = pools + "/{pool}"
		tokens = pool + "/join-tokens"
		member = "/api/dustpan/v1/namespaces/{namespace}/runners/{runner}"
	)

	return slices.Concat(
		allowRoutes("TestPoolRoutes_NewPaths", "Operators manage pools and runners outside the CLI matrix.",
			RouteRef{Method: http.MethodGet, Path: pools},
			RouteRef{Method: http.MethodPost, Path: pools},
			RouteRef{Method: http.MethodGet, Path: pool},
			RouteRef{Method: http.MethodPatch, Path: pool},
			RouteRef{Method: http.MethodDelete, Path: pool},
			RouteRef{Method: http.MethodGet, Path: tokens},
			RouteRef{Method: http.MethodPost, Path: tokens},
			RouteRef{Method: http.MethodPost, Path: tokens + "/{id}/revoke"},
			RouteRef{Method: http.MethodGet, Path: pool + "/runners"},
			RouteRef{Method: http.MethodPost, Path: member + "/drain"},
			RouteRef{Method: http.MethodPost, Path: member + "/retire"},
		),
		allowRoutes("TestRunnerRefusesRevokedJoinAndRetiredKey", "Only a runner sends a signed join request.",
			RouteRef{Method: http.MethodPost, Path: "/runner/v1/join"},
		),
	)
}
