package sqlite

// Hostile checks of the agent write and of the staged agent records:
// each guard rejects bad input even when every other guard is gone.
//
// This file is an internal test, not a black-box _test package: each test
// sends hostile input to one unexported guard (checkAgentWrite,
// checkConnectWrite, checkSponsors, checkStagedAgentRecords) alone. Through
// the exported API, the service, the constructor of the write and the
// foreign keys stop the same input first, so a black-box test cannot show
// that the guard stops it by itself.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestCheckAgentWriteRejectsRepeatedSponsor reaches the map guard of
// checkAgentWrite with a repeated sponsor before any insert and expects
// its own refusal. It does not rely on the PRIMARY KEY of agent_sponsor.
func TestCheckAgentWriteRejectsRepeatedSponsor(t *testing.T) {
	t.Parallel()

	at := time.UnixMilli(1).UTC()
	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-agent", Subject: principal.AgentSubject,
		DisplayName: "agent", Kind: principal.KindAgent, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	sponsors := []principal.AgentSponsor{
		{PrincipalID: p.ID, SponsorID: "prn-sponsor", AddedBy: "prn-sponsor", AddedAt: at},
		{PrincipalID: p.ID, SponsorID: "prn-sponsor", AddedBy: "prn-sponsor", AddedAt: at},
	}

	record := principal.AgentRecord{
		PrincipalID: p.ID, FallbackGroupID: "", CreatorID: "prn-sponsor", CreatedAt: at,
	}

	if err := checkAgentWrite(p, sponsors, record); err == nil {
		t.Fatal("checkAgentWrite of a repeated sponsor = nil, want an error")
	}
}

// TestCheckAgentWriteRejectsWrongPrincipal reaches the kind and subject
// guard of checkAgentWrite alone (a principal of another kind, and a
// wrong subject) and expects its own refusal. The other layer that also
// catches it: CreatePrincipal refuses the kind agent, and
// ValidateSubject refuses the subject dusty for any other kind.
func TestCheckAgentWriteRejectsWrongPrincipal(t *testing.T) {
	t.Parallel()

	at := time.UnixMilli(1).UTC()
	cases := []principal.Principal{
		{
			CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-agent", Subject: principal.AgentSubject,
			DisplayName: "agent", Kind: principal.KindPerson, Source: principal.SourceLocal,
			Namespace: "", GroupCount: 0, BreakGlass: false,
		},
		{
			CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-agent", Subject: "wrong-subject",
			DisplayName: "agent", Kind: principal.KindAgent, Source: principal.SourceLocal,
			Namespace: "", GroupCount: 0, BreakGlass: false,
		},
	}

	for _, p := range cases {
		sponsors := []principal.AgentSponsor{
			{PrincipalID: p.ID, SponsorID: "prn-sponsor", AddedBy: "prn-sponsor", AddedAt: at},
		}
		record := principal.AgentRecord{
			PrincipalID: p.ID, FallbackGroupID: "", CreatorID: "prn-sponsor", CreatedAt: at,
		}

		if err := checkAgentWrite(p, sponsors, record); err == nil {
			t.Fatalf("checkAgentWrite of principal %+v = nil, want an error", p)
		}
	}
}

// TestCheckAgentWriteRejectsSponsorOfAnotherRecord reaches the guard of
// checkAgentWrite that ties each sponsor row to the principal and to its
// record alone: a sponsor row that names another principal, and a record
// that names another principal, are refused. The valid write passes, so the
// refusal comes from that guard. The other layer that also catches it: the
// adapter builds the sponsor rows from the principal ID of the write.
func TestCheckAgentWriteRejectsSponsorOfAnotherRecord(t *testing.T) {
	t.Parallel()

	at := time.UnixMilli(1).UTC()
	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-agent", Subject: principal.AgentSubject,
		DisplayName: "agent", Kind: principal.KindAgent, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	cases := []struct {
		name           string
		sponsorOf      string
		recordOf       string
		wantErrInvalid bool
	}{
		{name: "the valid write", sponsorOf: p.ID, recordOf: p.ID, wantErrInvalid: false},
		{name: "a sponsor row of another principal", sponsorOf: "prn-other", recordOf: p.ID, wantErrInvalid: true},
		{name: "a record of another principal", sponsorOf: p.ID, recordOf: "prn-other", wantErrInvalid: true},
	}

	for _, tc := range cases {
		sponsors := []principal.AgentSponsor{
			{PrincipalID: tc.sponsorOf, SponsorID: "prn-sponsor", AddedBy: "prn-sponsor", AddedAt: at},
		}
		record := principal.AgentRecord{
			PrincipalID: tc.recordOf, FallbackGroupID: "", CreatorID: "prn-sponsor", CreatedAt: at,
		}

		err := checkAgentWrite(p, sponsors, record)
		if got := errors.Is(err, principal.ErrInvalid); got != tc.wantErrInvalid {
			t.Errorf("checkAgentWrite of %s = %v, want ErrInvalid: %t", tc.name, err, tc.wantErrInvalid)
		}
	}
}

// TestCheckStagedAgentRecordsWithoutPrincipal runs the staged check
// before the swap and expects its own refusal error (backup.ErrCorrupt
// with that text). It does not rely on the foreign key at swap.
func TestCheckStagedAgentRecordsWithoutPrincipal(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	ctx := t.Context()

	// One connection only: the pragma changes the connection it runs on, so
	// the seed rows and the check below must use that same connection.
	s.conn.SetMaxOpenConns(1)
	if _, err := s.conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("disable foreign keys: %v", err)
	}

	insertPerson := "INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms)" +
		" VALUES ('prn-person', 'person@example.com', 'person', 1, 1)"
	if _, err := s.conn.ExecContext(ctx, insertPerson); err != nil {
		t.Fatalf("insert person: %v", err)
	}

	insertRecord := "INSERT INTO agent_record (principal_id, fallback_group_id, creator_id, created_at_ms)" +
		" VALUES ('prn-ghost', '', 'prn-person', 1)"
	if _, err := s.conn.ExecContext(ctx, insertRecord); err != nil {
		t.Fatalf("insert ghost record: %v", err)
	}

	insertSponsor := "INSERT INTO agent_sponsor (principal_id, sponsor_id, added_by, added_at_ms)" +
		" VALUES ('prn-ghost', 'prn-person', 'prn-person', 1)"
	if _, err := s.conn.ExecContext(ctx, insertSponsor); err != nil {
		t.Fatalf("insert ghost sponsor: %v", err)
	}

	err := checkStagedAgentRecords(ctx, s.conn)
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("check = %v, want ErrCorrupt", err)
	}

	if err == nil || !strings.Contains(err.Error(), "agent records without their agent principal") {
		t.Fatalf("check = %v, want the refusal of agent records without their agent principal", err)
	}
}

// TestCheckStagedAgentRecordsRefusesSeparatedRows runs the staged check
// alone, with foreign keys off, on each staged shape that separates an agent
// from its record or its sponsors. Each case fails when its query is removed.
func TestCheckStagedAgentRecordsRefusesSeparatedRows(t *testing.T) {
	t.Parallel()

	person := func(id string) string {
		return "INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms)" +
			" VALUES ('" + id + "', '" + id + "@example.com', 'person', 1, 1)"
	}
	agentPrincipal := "INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms)" +
		" VALUES ('prn-agent', 'dusty', 'agent', 1, 1)"
	servicePrincipal := "INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms)" +
		" VALUES ('prn-service', 'service-sponsor', 'service', 1, 1)"
	record := "INSERT INTO agent_record (principal_id, fallback_group_id, creator_id, created_at_ms)" +
		" VALUES ('prn-agent', '', 'prn-a', 1)"
	sponsor := func(id string) string {
		return "INSERT INTO agent_sponsor (principal_id, sponsor_id, added_by, added_at_ms)" +
			" VALUES ('prn-agent', '" + id + "', 'prn-a', 1)"
	}
	personAgent := "INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms)" +
		" VALUES ('prn-agent', 'dusty', 'person', 1, 1)"
	recordOfUnknownCreator := "INSERT INTO agent_record (principal_id, fallback_group_id, creator_id, created_at_ms)" +
		" VALUES ('prn-agent', '', 'prn-missing', 1)"
	sponsorOfUnknownAdder := "INSERT INTO agent_sponsor (principal_id, sponsor_id, added_by, added_at_ms)" +
		" VALUES ('prn-agent', 'prn-a', 'prn-missing', 1)"

	cases := []struct {
		name  string
		stmts []string
		want  string
	}{
		{
			name:  "a record whose principal is a person",
			stmts: []string{person("prn-a"), personAgent, record, sponsor("prn-a")},
			want:  "agent records without their agent principal",
		},
		{
			name:  "a record with an unknown creator",
			stmts: []string{person("prn-a"), agentPrincipal, recordOfUnknownCreator, sponsor("prn-a")},
			want:  "agent records without their agent principal",
		},
		{
			name:  "a sponsor row with no record",
			stmts: []string{person("prn-a"), sponsor("prn-a")},
			want:  "agent sponsors without their record or with an invalid sponsor",
		},
		{
			name:  "a sponsor row with an unknown adder",
			stmts: []string{person("prn-a"), agentPrincipal, record, sponsorOfUnknownAdder},
			want:  "agent sponsors without their record or with an invalid sponsor",
		},
		{
			name:  "a sponsor that is not a person",
			stmts: []string{person("prn-a"), agentPrincipal, servicePrincipal, record, sponsor("prn-service")},
			want:  "agent sponsors without their record or with an invalid sponsor",
		},
		{
			name:  "a record with no sponsor",
			stmts: []string{person("prn-a"), agentPrincipal, record},
			want:  "agent records that hold 0 or more than 5 sponsors",
		},
		{
			name: "a record with six sponsors",
			stmts: []string{
				person("prn-a"), person("prn-b"), person("prn-c"),
				person("prn-d"), person("prn-e"), person("prn-f"),
				agentPrincipal, record,
				sponsor("prn-a"), sponsor("prn-b"), sponsor("prn-c"),
				sponsor("prn-d"), sponsor("prn-e"), sponsor("prn-f"),
			},
			want: "agent records that hold 0 or more than 5 sponsors",
		},
		{
			name:  "an agent principal with no record",
			stmts: []string{person("prn-a"), agentPrincipal},
			want:  "agent principals without their record",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkStagedRefused(t, tc.stmts, tc.want)
		})
	}
}

// checkStagedRefused seeds the statements with foreign keys off and fails the
// test unless checkStagedAgentRecords refuses them with the text want.
func checkStagedRefused(t *testing.T, stmts []string, want string) {
	t.Helper()

	s := openInternalTemplated(t)
	ctx := t.Context()

	// One connection only: the pragma changes the connection it runs on, so
	// the seed rows and the check below must use that same connection.
	s.conn.SetMaxOpenConns(1)
	if _, err := s.conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("disable foreign keys: %v", err)
	}

	for _, stmt := range stmts {
		if _, err := s.conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}

	err := checkStagedAgentRecords(ctx, s.conn)
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("check = %v, want ErrCorrupt", err)
	}

	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("check = %v, want the refusal %q", err, want)
	}
}

// TestCheckConnectWriteRejectsHostileWrites reaches checkConnectWrite
// alone, before any insert, with each write that NewConnectWrite refuses.
// The other layers that also catch it: NewConnectWrite and the service.
func TestCheckConnectWriteRejectsHostileWrites(t *testing.T) {
	t.Parallel()

	at := time.UnixMilli(1).UTC()
	dusty := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: "prn-agent", Subject: principal.AgentSubject,
		DisplayName: "agent", Kind: principal.KindAgent, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: false,
	}
	person := dusty
	person.Kind = principal.KindPerson
	other := dusty
	other.Subject = "wrong-subject"
	zero := dusty
	zero.ID, zero.Subject, zero.Kind = "", "", ""

	cases := []struct {
		name     string
		p        principal.Principal
		sponsors []string
	}{
		{name: "a principal with no ID, subject or kind", p: zero, sponsors: []string{"prn-a"}},
		{name: "no sponsor", p: dusty, sponsors: nil},
		{name: "six sponsors", p: dusty, sponsors: []string{"prn-a", "prn-b", "prn-c", "prn-d", "prn-e", "prn-f"}},
		{name: "a repeated sponsor", p: dusty, sponsors: []string{"prn-a", "prn-a"}},
		{name: "a principal of another kind", p: person, sponsors: []string{"prn-a"}},
		{name: "another subject", p: other, sponsors: []string{"prn-a"}},
	}

	for _, tc := range cases {
		if err := checkConnectWrite(tc.p, tc.sponsors); !errors.Is(err, principal.ErrInvalid) {
			t.Errorf("checkConnectWrite of %s = %v, want ErrInvalid", tc.name, err)
		}
	}
}

// TestCheckGrantFenceRefusesAStaleFence reaches checkGrantFence alone, inside
// a transaction, with a fence whose failover version is not the version of the
// namespace, and with a fence of a namespace that does not exist. Each is
// refused with ErrConnectFenceStale. The current fence passes, and a grant on
// the installation needs no fence. The other layers that also catch a stale
// fence: connectFences before the transaction, and the service.
func TestCheckGrantFenceRefusesAStaleFence(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	ctx := t.Context()

	name := namespace.Name("fence-check")
	seed := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.UnixMilli(1).UTC(), Name: name,
		PrimaryInstallation: "test", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(ctx, seed); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	grantOn := func(obj identity.Object, version int64) agent.GrantWrite {
		var g access.Grant
		g.Object = obj

		return agent.GrantWrite{
			Grant: g,
			Fence: namespace.Fence{Namespace: obj.Namespace(), FailoverVersion: version},
			Check: nil,
		}
	}

	cases := []struct {
		name string
		gw   agent.GrantWrite
		want error
	}{
		{name: "the current fence", gw: grantOn(identity.NamespaceObject(name), 1), want: nil},
		{name: "a stale fence", gw: grantOn(identity.NamespaceObject(name), 2), want: agent.ErrConnectFenceStale},
		{
			name: "a namespace that does not exist",
			gw:   grantOn(identity.NamespaceObject("no-such-namespace"), 1), want: agent.ErrConnectFenceStale,
		},
		{name: "the installation", gw: grantOn(identity.ServerObject(), 0), want: nil},
	}

	for _, tc := range cases {
		err := s.inTx(ctx, func(q *db.Queries) error { return checkGrantFence(ctx, q, tc.gw) })
		if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("checkGrantFence of %s = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestConnectModelRefusesAZeroWrite sends a ConnectWrite that skips its
// constructor to the adapter: it stores no row and does not panic.
func TestConnectModelRefusesAZeroWrite(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)

	if err := s.ConnectModel(t.Context(), agent.ConnectWrite{}); !errors.Is(err, principal.ErrInvalid) {
		t.Fatalf("ConnectModel of a zero write = %v, want ErrInvalid", err)
	}

	// The install makes the built-in housekeeping principals (the source
	// builtin). The count leaves them out: a zero write makes no other row.
	var n int

	row := s.conn.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM principals WHERE source <> 'builtin'`)
	if err := row.Scan(&n); err != nil {
		t.Fatalf("count principals: %v", err)
	}

	if n != 0 {
		t.Fatalf("principals after a zero write = %d, want 0", n)
	}
}

// TestCheckSponsorsRefusesADisabledPerson reaches the kind and disabled
// check of checkSponsors alone, with a disabled person stored before the
// call, as if the service check did not exist. The other layer that also
// catches it: the connect service refuses a caller that is a disabled
// person before the write reaches the store.
func TestCheckSponsorsRefusesADisabledPerson(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	ctx := t.Context()

	insert := "INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms, disabled_at_ms)" +
		" VALUES ('prn-disabled-sponsor', 'disabled-sponsor@example.com', 'person', 1, 1, 1)"
	if _, err := s.conn.ExecContext(ctx, insert); err != nil {
		t.Fatalf("insert disabled person: %v", err)
	}

	insertActive := "INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms, disabled_at_ms)" +
		" VALUES ('prn-active-sponsor', 'active-sponsor@example.com', 'person', 1, 1, NULL)"
	if _, err := s.conn.ExecContext(ctx, insertActive); err != nil {
		t.Fatalf("insert active person: %v", err)
	}

	if err := checkSponsors(ctx, s.queries, []string{"prn-active-sponsor"}); err != nil {
		t.Fatalf("checkSponsors of an active person = %v, want nil", err)
	}

	insertService := "INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms, disabled_at_ms)" +
		" VALUES ('prn-service-sponsor', 'service-sponsor', 'service', 1, 1, NULL)"
	if _, err := s.conn.ExecContext(ctx, insertService); err != nil {
		t.Fatalf("insert service principal: %v", err)
	}

	for _, id := range []string{"prn-disabled-sponsor", "prn-service-sponsor", "prn-missing-sponsor"} {
		err := checkSponsors(ctx, s.queries, []string{id})
		if !errors.Is(err, agent.ErrConnectSponsorInvalid) {
			t.Errorf("checkSponsors of %s = %v, want ErrConnectSponsorInvalid", id, err)
		}
	}
}
