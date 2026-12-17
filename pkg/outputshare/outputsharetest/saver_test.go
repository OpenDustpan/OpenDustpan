package outputsharetest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/triggersvc"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
)

type saverPorts struct {
	trigger.Store
	principal.RecordStore
	identity.Authorizer
	saved   trigger.Trigger
	person  principal.Principal
	revoked bool
}

func (s *saverPorts) Get(_ context.Context, ns namespace.Name, id trigger.ID) (trigger.Trigger, error) {
	if ns != s.saved.Unit.Namespace || id != s.saved.ID {
		return trigger.Trigger{}, trigger.ErrNotFound
	}
	return s.saved, nil
}

func (s *saverPorts) GetPrincipalBySubject(_ context.Context, subject string) (principal.Principal, error) {
	if subject != s.person.Subject {
		return principal.Principal{}, principal.ErrNotFound
	}
	return s.person, nil
}

func (s *saverPorts) Authorize(_ context.Context, p identity.Principal, a identity.Action, u identity.Object) error {
	if p.Subject != s.person.Subject || u.UnitID() != "source" || a != identity.ActionUnitReadOutputs || s.revoked {
		return identity.ErrDenied
	}
	return nil
}

func TestCurrentOutputSaver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*saverPorts)
	}{
		{"missing", func(s *saverPorts) { s.saved.LastSaver = "" }},
		{"deleted", func(s *saverPorts) { s.person = principal.Principal{} }},
		{"disabled", func(s *saverPorts) { s.person.DisabledAt = time.Unix(1, 0) }},
		{"recreated", func(s *saverPorts) { s.person.ID = "prn-new" }},
		{"revoked", func(s *saverPorts) { s.revoked = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := new(saverPorts)
			s.saved.ID, s.saved.Kind, s.saved.Enabled = "trg-1", trigger.KindFollows, true
			s.saved.Unit = graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "consumer"}
			s.saved.Source = graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "source"}
			s.saved.LastSaver, s.saved.LastSaverID = "user:ada", "prn-first"
			s.person.Subject, s.person.ID, s.person.Kind = s.saved.LastSaver, s.saved.LastSaverID, principal.KindPerson
			c, err := trigger.NewOutputReadCheck(s, triggersvc.SaverRecords{Records: s}, s)
			if err != nil {
				t.Fatal(err)
			}
			u, err := identity.UnitObject("opentofu", "acme", "prod")
			if err != nil {
				t.Fatal(err)
			}
			read := trigger.OutputRead{
				Namespace: "acme", Trigger: s.saved.ID, Unit: s.saved.Unit,
				Source: u.WithUnitID("source"), Caller: nil, Secret: false,
			}
			if err = c.Allow(t.Context(), read); err != nil {
				t.Fatal(err)
			}
			tc.change(s)
			if err = c.Allow(t.Context(), read); !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("next read = %v, want denial", err)
			}
		})
	}
}
