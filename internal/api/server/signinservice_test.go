package server_test

import (
	"context"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// boundProviders is a signinsvc.Bindings in which each provider has its record.
type boundProviders struct{}

func (boundProviders) Bind(context.Context, string) error { return nil }

func (boundProviders) CheckStored(context.Context, *session.ProviderConfig) error { return nil }

// newTestSignInService returns the sign-in service over the store st, as the
// server builds it: no group applier, and the principal records, the session
// generations and the temporary administrators of st.
func newTestSignInService(
	t *testing.T, st *sqlite.Store, sessions *session.Sessions, principals *principal.Service,
) *signinsvc.Service {
	t.Helper()

	svc, err := signinsvc.New(signinsvc.Config{
		Bindings:       boundProviders{},
		Principals:     principals,
		Accounts:       st,
		Disabler:       st,
		Generations:    st,
		Sessions:       sessions,
		Audit:          audit.ServerStore(st),
		TempAdmins:     st,
		Groups:         nil,
		Removals:       nil,
		States:         st,
		SecondFactor:   nil,
		NextToSSO:      nil,
		Locks:          st,
		NameKeys:       st,
		Logger:         slog.New(slog.DiscardHandler),
		OnAuditFailure: nil,
	})
	if err != nil {
		t.Fatalf("sign-in service: %v", err)
	}

	return svc
}
