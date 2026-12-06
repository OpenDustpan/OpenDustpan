package principaltest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/principal"
)

// testAgentRecordStoreRoundTrip is the conformance test
// TestAgentRecordStoreRoundTrip: an agent record with its sponsors round
// trips through the store.
func testAgentRecordStoreRoundTrip(t *testing.T, s principal.Store) {
	t.Helper()

	ctx := t.Context()
	sponsor := mustPerson(t, s, "sponsor@example.com")
	creator := sponsor.ID

	p := principal.Principal{
		CreatedAt:   at(2),
		UpdatedAt:   at(2),
		DisabledAt:  time.Time{},
		ID:          "prn-agent-round-trip",
		Subject:     "dusty",
		DisplayName: "dusty",
		Kind:        principal.KindAgent,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	record := principal.AgentRecord{
		PrincipalID:     p.ID,
		FallbackGroupID: "",
		CreatorID:       creator,
		CreatedAt:       at(2),
	}

	sponsors := []principal.AgentSponsor{{
		PrincipalID: p.ID,
		SponsorID:   sponsor.ID,
		AddedBy:     creator,
		AddedAt:     at(2),
	}}

	if err := s.CreateAgentRecord(ctx, p, sponsors, record, entry()); err != nil {
		t.Fatalf("CreateAgentRecord = %v, want nil", err)
	}

	got, gotSponsors, err := s.GetAgentRecord(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetAgentRecord = %v, want nil", err)
	}

	if got != record {
		t.Fatalf("GetAgentRecord = %+v, want %+v", got, record)
	}

	if len(gotSponsors) != 1 || gotSponsors[0] != sponsors[0] {
		t.Fatalf("GetAgentRecord sponsors = %+v, want %+v", gotSponsors, sponsors)
	}

	stored, err := s.GetPrincipalBySubject(ctx, "dusty")
	if err != nil {
		t.Fatalf("GetPrincipalBySubject(dusty) = %v, want nil", err)
	}

	if stored.ID != p.ID || stored.Kind != principal.KindAgent {
		t.Fatalf("GetPrincipalBySubject(dusty) = %+v, want the agent record", stored)
	}
}

// hostileAgentSponsors is one hostile sponsor list of
// TestAgentRecordStoreRefusesHostileSponsors: the write stores no row.
type hostileAgentSponsors struct {
	name string
	make func(t *testing.T, s principal.Store) []string
}

// testAgentRecordStoreRefusesHostileSponsors is the conformance test
// TestAgentRecordStoreRefusesHostileSponsors: the hostile table of the
// agent record. Each write stores no row.
func testAgentRecordStoreRefusesHostileSponsors(t *testing.T, s principal.Store) {
	t.Helper()

	ctx := t.Context()
	sponsor := mustPerson(t, s, "sponsor@example.com")

	second := mustPerson(t, s, "second@example.com")
	third := mustPerson(t, s, "third@example.com")
	fourth := mustPerson(t, s, "fourth@example.com")
	fifth := mustPerson(t, s, "fifth@example.com")
	sixth := mustPerson(t, s, "sixth@example.com")

	service := mustService(t, s, "svc-hostile")
	disabled := mustDisabledPerson(t, s, "disabled@example.com")

	cases := []hostileAgentSponsors{
		{name: "no sponsor", make: func(*testing.T, principal.Store) []string { return nil }},
		{
			name: "six sponsors",
			make: func(*testing.T, principal.Store) []string {
				return []string{sponsor.ID, second.ID, third.ID, fourth.ID, fifth.ID, sixth.ID}
			},
		},
		{
			name: "one sponsor twice",
			make: func(*testing.T, principal.Store) []string { return []string{sponsor.ID, sponsor.ID} },
		},
		{
			name: "a service principal",
			make: func(*testing.T, principal.Store) []string { return []string{service.ID} },
		},
		{
			name: "a disabled person",
			make: func(*testing.T, principal.Store) []string { return []string{disabled.ID} },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := principal.Principal{
				CreatedAt:   at(3),
				UpdatedAt:   at(3),
				DisabledAt:  time.Time{},
				ID:          "prn-agent-hostile",
				Subject:     "dusty",
				DisplayName: "dusty",
				Kind:        principal.KindAgent,
				Source:      principal.SourceLocal,
				Namespace:   "",
				GroupCount:  0,
				BreakGlass:  false,
			}

			sponsors := make([]principal.AgentSponsor, 0, len(tc.make(t, s)))
			for _, id := range tc.make(t, s) {
				sponsors = append(sponsors, principal.AgentSponsor{
					PrincipalID: p.ID,
					SponsorID:   id,
					AddedBy:     sponsor.ID,
					AddedAt:     at(3),
				})
			}

			record := principal.AgentRecord{
				PrincipalID:     p.ID,
				FallbackGroupID: "",
				CreatorID:       sponsor.ID,
				CreatedAt:       at(3),
			}

			if err := s.CreateAgentRecord(ctx, p, sponsors, record, entry()); err == nil {
				t.Fatalf("CreateAgentRecord of %s = nil, want an error", tc.name)
			}

			if _, _, err := s.GetAgentRecord(ctx, p.ID); !errors.Is(err, principal.ErrNotFound) {
				t.Fatalf("GetAgentRecord = %v, want ErrNotFound: the write stored no row", err)
			}

			if _, err := s.GetPrincipalBySubject(ctx, "dusty"); !errors.Is(err, principal.ErrNotFound) {
				t.Fatalf("GetPrincipalBySubject(dusty) = %v, want ErrNotFound: the write stored no row", err)
			}
		})
	}

	t.Run("a second dusty", func(t *testing.T) {
		testAgentRecordStoreRefusesASecondDusty(t, s, sponsor)
	})
}

// testAgentRecordStoreRefusesASecondDusty is part of
// TestAgentRecordStoreRefusesHostileSponsors: a second subject dusty stores
// no row.
func testAgentRecordStoreRefusesASecondDusty(t *testing.T, s principal.Store, sponsor principal.Principal) {
	t.Helper()

	ctx := t.Context()

	first := principal.Principal{
		CreatedAt:   at(4),
		UpdatedAt:   at(4),
		DisabledAt:  time.Time{},
		ID:          "prn-agent-first",
		Subject:     "dusty",
		DisplayName: "dusty",
		Kind:        principal.KindAgent,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	sponsors := []principal.AgentSponsor{{
		PrincipalID: first.ID,
		SponsorID:   sponsor.ID,
		AddedBy:     sponsor.ID,
		AddedAt:     at(4),
	}}

	record := principal.AgentRecord{
		PrincipalID:     first.ID,
		FallbackGroupID: "",
		CreatorID:       sponsor.ID,
		CreatedAt:       at(4),
	}

	if err := s.CreateAgentRecord(ctx, first, sponsors, record, entry()); err != nil {
		t.Fatalf("CreateAgentRecord = %v, want nil", err)
	}

	other := first
	other.ID = "prn-agent-second"
	otherSponsors := []principal.AgentSponsor{{
		PrincipalID: other.ID,
		SponsorID:   sponsor.ID,
		AddedBy:     sponsor.ID,
		AddedAt:     at(5),
	}}
	otherRecord := record
	otherRecord.PrincipalID = other.ID
	otherRecord.CreatedAt = at(5)

	if err := s.CreateAgentRecord(ctx, other, otherSponsors, otherRecord, entry()); err == nil {
		t.Fatal("CreateAgentRecord of a second dusty = nil, want an error")
	}

	if _, _, err := s.GetAgentRecord(ctx, other.ID); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("GetAgentRecord of the second dusty = %v, want ErrNotFound", err)
	}

	if _, err := s.GetPrincipalBySubject(ctx, "dusty"); err != nil {
		t.Fatalf("GetPrincipalBySubject(dusty) = %v, want the first record", err)
	}
}

// mustPerson stores a person with the given subject and returns it.
func mustPerson(t *testing.T, s principal.Store, subject string) principal.Principal {
	t.Helper()

	return mustPrincipal(t, s, subject, principal.KindPerson)
}

// mustService stores a service principal with the subject subject.
func mustService(t *testing.T, s principal.Store, subject string) principal.Principal {
	t.Helper()

	return mustPrincipal(t, s, subject, principal.KindService)
}

// mustDisabledPerson stores a disabled person and returns it.
func mustDisabledPerson(t *testing.T, s principal.Store, subject string) principal.Principal {
	t.Helper()

	p := mustPrincipal(t, s, subject, principal.KindPerson)

	if err := s.DisablePrincipal(t.Context(), p.ID, entry()); err != nil {
		t.Fatalf("DisablePrincipal(%q) = %v, want nil", subject, err)
	}

	disabled, err := s.GetPrincipal(t.Context(), p.ID)
	if err != nil {
		t.Fatalf("GetPrincipal(%q) = %v, want nil", subject, err)
	}

	return disabled
}

// mustPrincipal stores one principal and returns it.
func mustPrincipal(t *testing.T, s principal.Store, subject string, kind principal.Kind) principal.Principal {
	t.Helper()

	p := principal.Principal{
		CreatedAt:   at(1),
		UpdatedAt:   at(1),
		DisabledAt:  time.Time{},
		ID:          "prn-test-" + subject[:4],
		Subject:     subject,
		DisplayName: subject,
		Kind:        kind,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	if err := s.CreatePrincipal(t.Context(), p, entry()); err != nil {
		t.Fatalf("CreatePrincipal(%q) = %v, want nil", subject, err)
	}

	stored, err := s.GetPrincipalBySubject(t.Context(), subject)
	if err != nil {
		t.Fatalf("GetPrincipalBySubject(%q) = %v, want nil", subject, err)
	}

	return stored
}
