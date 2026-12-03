package postgres

// Hostile checks of the agent write and of the staged agent records:
// each guard rejects bad input even when every other guard is gone.
// Skips without a PostgreSQL database.
//
// This file is an internal test, not a black-box _test package: each test
// sends hostile input to one unexported guard (checkAgentWrite,
// checkConnectWrite, checkSponsors, checkStagedAgentRecords) alone. Through
// the exported API, the service, the constructor of the write and the
// foreign keys stop the same input first, so a black-box test cannot show
// that the guard stops it by itself.

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

const agentChecksURL = "DUSTPAN_TEST_POSTGRES_URL"

func agentChecksOpen(t *testing.T) *Store {
	t.Helper()
	base := os.Getenv(agentChecksURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL agent checks", agentChecksURL)
	}
	st, err := Open(t.Context(), base)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)

	return st
}

// agentChecksIsolated opens a store in a fresh schema of the test
// database, so a row of one test cannot reach another test.
func agentChecksIsolated(t *testing.T) *Store {
	t.Helper()

	base := os.Getenv(agentChecksURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL agent checks", agentChecksURL)
	}

	st, err := Open(t.Context(), pgtest.MigratedURL(t, base))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)

	return st
}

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

	st := agentChecksOpen(t)
	ctx := t.Context()

	staging := "restore_stage_agentchecks"
	if err := st.createStagingSchema(ctx, staging); err != nil {
		t.Fatalf("create staging schema: %v", err)
	}
	t.Cleanup(func() {
		if err := st.dropStagingSchema(context.WithoutCancel(ctx), staging); err != nil {
			t.Errorf("drop staging schema: %v", err)
		}
	})

	for _, stmt := range agentForeignKeyDrops() {
		if _, err := st.pool.Exec(ctx, strings.ReplaceAll(stmt, "%[1]s", staging)); err != nil {
			t.Fatalf("drop foreign key %q: %v", stmt, err)
		}
	}

	// Insert a person principal and a ghost agent record into the staging
	// schema so the staged check refuses it.
	insertPerson := "INSERT INTO " + staging + ".principals" +
		" (id, subject, kind, created_at_ms, updated_at_ms)" +
		" VALUES ('prn-person', 'person@example.com', 'person', 1, 1)"
	if _, err := st.pool.Exec(ctx, insertPerson); err != nil {
		t.Fatalf("insert person: %v", err)
	}

	insertRecord := "INSERT INTO " + staging + ".agent_record" +
		" (principal_id, fallback_group_id, creator_id, created_at_ms)" +
		" VALUES ('prn-ghost', '', 'prn-person', 1)"
	if _, err := st.pool.Exec(ctx, insertRecord); err != nil {
		t.Fatalf("insert ghost record: %v", err)
	}

	insertSponsor := "INSERT INTO " + staging + ".agent_sponsor" +
		" (principal_id, sponsor_id, added_by, added_at_ms)" +
		" VALUES ('prn-ghost', 'prn-person', 'prn-person', 1)"
	if _, err := st.pool.Exec(ctx, insertSponsor); err != nil {
		t.Fatalf("insert ghost sponsor: %v", err)
	}

	err := checkStagedAgentRecords(ctx, st.pool, staging)
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("check = %v, want ErrCorrupt", err)
	}

	if err == nil || !strings.Contains(err.Error(), "agent records without their agent principal") {
		t.Fatalf("check = %v, want the refusal of agent records without their agent principal", err)
	}
}

// TestCheckStagedAgentRecordsRefusesSeparatedRows runs the staged check
// alone on each staged shape that separates an agent from its record or its
// sponsors. Each case fails when its query is removed.
func TestCheckStagedAgentRecordsRefusesSeparatedRows(t *testing.T) {
	t.Parallel()

	person := func(id string) string {
		return "INSERT INTO %[1]s.principals (id, subject, kind, created_at_ms, updated_at_ms)" +
			" VALUES ('" + id + "', '" + id + "@example.com', 'person', 1, 1)"
	}
	agentPrincipal := "INSERT INTO %[1]s.principals (id, subject, kind, created_at_ms, updated_at_ms)" +
		" VALUES ('prn-agent', 'dusty', 'agent', 1, 1)"
	servicePrincipal := "INSERT INTO %[1]s.principals (id, subject, kind, created_at_ms, updated_at_ms)" +
		" VALUES ('prn-service', 'service-sponsor', 'service', 1, 1)"
	record := "INSERT INTO %[1]s.agent_record (principal_id, fallback_group_id, creator_id, created_at_ms)" +
		" VALUES ('prn-agent', '', 'prn-a', 1)"
	sponsor := func(id string) string {
		return "INSERT INTO %[1]s.agent_sponsor (principal_id, sponsor_id, added_by, added_at_ms)" +
			" VALUES ('prn-agent', '" + id + "', 'prn-a', 1)"
	}
	personAgent := "INSERT INTO %[1]s.principals (id, subject, kind, created_at_ms, updated_at_ms)" +
		" VALUES ('prn-agent', 'dusty', 'person', 1, 1)"
	recordOfUnknownCreator := "INSERT INTO %[1]s.agent_record" +
		" (principal_id, fallback_group_id, creator_id, created_at_ms) VALUES ('prn-agent', '', 'prn-missing', 1)"
	sponsorOfUnknownAdder := "INSERT INTO %[1]s.agent_sponsor (principal_id, sponsor_id, added_by, added_at_ms)" +
		" VALUES ('prn-agent', 'prn-a', 'prn-missing', 1)"

	cases := []struct {
		name    string
		staging string
		stmts   []string
		want    string
	}{
		{
			name: "a record whose principal is a person", staging: "restore_stage_agentchecks_personrecord",
			stmts: []string{person("prn-a"), personAgent, record, sponsor("prn-a")},
			want:  "agent records without their agent principal",
		},
		{
			name: "a record with an unknown creator", staging: "restore_stage_agentchecks_nocreator",
			stmts: []string{person("prn-a"), agentPrincipal, recordOfUnknownCreator, sponsor("prn-a")},
			want:  "agent records without their agent principal",
		},
		{
			name: "a sponsor row with no record", staging: "restore_stage_agentchecks_sponsornorecord",
			stmts: []string{person("prn-a"), sponsor("prn-a")},
			want:  "agent sponsors without their record or with an invalid sponsor",
		},
		{
			name: "a sponsor row with an unknown adder", staging: "restore_stage_agentchecks_noadder",
			stmts: []string{person("prn-a"), agentPrincipal, record, sponsorOfUnknownAdder},
			want:  "agent sponsors without their record or with an invalid sponsor",
		},
		{
			name: "a sponsor that is not a person", staging: "restore_stage_agentchecks_notperson",
			stmts: []string{person("prn-a"), agentPrincipal, servicePrincipal, record, sponsor("prn-service")},
			want:  "agent sponsors without their record or with an invalid sponsor",
		},
		{
			name: "a record with no sponsor", staging: "restore_stage_agentchecks_nosponsor",
			stmts: []string{person("prn-a"), agentPrincipal, record},
			want:  "agent records that hold 0 or more than 5 sponsors",
		},
		{
			name: "a record with six sponsors", staging: "restore_stage_agentchecks_sixsponsors",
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
			name: "an agent principal with no record", staging: "restore_stage_agentchecks_norecord",
			stmts: []string{person("prn-a"), agentPrincipal},
			want:  "agent principals without their record",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkStagedRefused(t, tc.staging, tc.stmts, tc.want)
		})
	}
}

// checkStagedRefused seeds the statements into a staging schema and fails the
// test unless checkStagedAgentRecords refuses them with the text want.
func checkStagedRefused(t *testing.T, staging string, stmts []string, want string) {
	t.Helper()

	st := agentChecksIsolated(t)
	ctx := t.Context()

	if err := st.createStagingSchema(ctx, staging); err != nil {
		t.Fatalf("create staging schema: %v", err)
	}
	t.Cleanup(func() {
		if err := st.dropStagingSchema(context.WithoutCancel(ctx), staging); err != nil {
			t.Errorf("drop staging schema: %v", err)
		}
	})

	// The staging schema has the foreign keys of the live schema. The check
	// must refuse the rows without their help, so the case drops them first.
	for _, stmt := range append(agentForeignKeyDrops(), stmts...) {
		if _, err := st.pool.Exec(ctx, strings.ReplaceAll(stmt, "%[1]s", staging)); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}

	err := checkStagedAgentRecords(ctx, st.pool, staging)
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("check = %v, want ErrCorrupt", err)
	}

	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("check = %v, want the refusal %q", err, want)
	}
}

// agentForeignKeyDrops returns the statements that drop the foreign keys of
// the agent tables in the staging schema %[1]s.
func agentForeignKeyDrops() []string {
	return []string{
		"ALTER TABLE %[1]s.agent_sponsor DROP CONSTRAINT agent_sponsor_added_by_fkey",
		"ALTER TABLE %[1]s.agent_sponsor DROP CONSTRAINT agent_sponsor_principal_id_fkey",
		"ALTER TABLE %[1]s.agent_sponsor DROP CONSTRAINT agent_sponsor_sponsor_id_fkey",
		"ALTER TABLE %[1]s.agent_record DROP CONSTRAINT agent_record_creator_id_fkey",
		"ALTER TABLE %[1]s.agent_record DROP CONSTRAINT agent_record_principal_id_fkey",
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

// TestCheckGrantFenceRefusesAStaleFence reaches checkGrantFence and its
// checkFenceForUpdate alone, inside a transaction, with a fence whose failover
// version is not the version of the namespace, and with a fence of a
// namespace that does not exist. Each is refused with ErrConnectFenceStale.
// The current fence passes, and a grant on the installation needs no fence.
// The other layers that also catch a stale fence: connectFences before the
// transaction, and the service.
func TestCheckGrantFenceRefusesAStaleFence(t *testing.T) {
	t.Parallel()

	st := agentChecksIsolated(t)
	ctx := t.Context()

	name := namespace.Name("fence-check")
	seed := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: time.UnixMilli(1).UTC(), Name: name,
		PrimaryInstallation: "test", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := st.CreateNamespace(ctx, seed); err != nil {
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
		err := st.inTx(ctx, func(q *db.Queries) error { return checkGrantFence(ctx, q, tc.gw) })
		if !errors.Is(err, tc.want) {
			t.Errorf("checkGrantFence of %s = %v, want %v", tc.name, err, tc.want)
		}
	}

	// checkFenceForUpdate alone reports the namespace sentinels.
	err := st.inTx(ctx, func(q *db.Queries) error {
		return checkFenceForUpdate(ctx, q, namespace.Fence{Namespace: name, FailoverVersion: 2})
	})
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("checkFenceForUpdate of a stale fence = %v, want ErrFenced", err)
	}
}

// TestConnectModelRefusesAZeroWrite sends a ConnectWrite that skips its
// constructor to the adapter: it stores no row and does not panic.
func TestConnectModelRefusesAZeroWrite(t *testing.T) {
	t.Parallel()

	st := agentChecksOpen(t)

	if err := st.ConnectModel(t.Context(), agent.ConnectWrite{}); !errors.Is(err, principal.ErrInvalid) {
		t.Fatalf("ConnectModel of a zero write = %v, want ErrInvalid", err)
	}
}

// TestCheckSponsorsRefusesADisabledPerson reaches the kind and disabled
// check of checkSponsors alone, with a disabled person stored before the
// call, as if the service check did not exist. The other layer that also
// catches it: the connect service refuses a caller that is a disabled
// person before the write reaches the store.
func TestCheckSponsorsRefusesADisabledPerson(t *testing.T) {
	t.Parallel()

	st := agentChecksIsolated(t)
	ctx := t.Context()

	insert := "INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms, disabled_at_ms)" +
		" VALUES ('prn-disabled-sponsor', 'disabled-sponsor@example.com', 'person', 1, 1, 1)"
	if _, err := st.pool.Exec(ctx, insert); err != nil {
		t.Fatalf("insert disabled person: %v", err)
	}

	insertActive := "INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms, disabled_at_ms)" +
		" VALUES ('prn-active-sponsor', 'active-sponsor@example.com', 'person', 1, 1, NULL)"
	if _, err := st.pool.Exec(ctx, insertActive); err != nil {
		t.Fatalf("insert active person: %v", err)
	}

	q := db.New(st.pool)

	if err := checkSponsors(ctx, q, []string{"prn-active-sponsor"}); err != nil {
		t.Fatalf("checkSponsors of an active person = %v, want nil", err)
	}

	insertService := "INSERT INTO principals (id, subject, kind, created_at_ms, updated_at_ms, disabled_at_ms)" +
		" VALUES ('prn-service-sponsor', 'service-sponsor', 'service', 1, 1, NULL)"
	if _, err := st.pool.Exec(ctx, insertService); err != nil {
		t.Fatalf("insert service principal: %v", err)
	}

	for _, id := range []string{"prn-disabled-sponsor", "prn-service-sponsor", "prn-missing-sponsor"} {
		err := checkSponsors(ctx, q, []string{id})
		if !errors.Is(err, agent.ErrConnectSponsorInvalid) {
			t.Errorf("checkSponsors of %s = %v, want ErrConnectSponsorInvalid", id, err)
		}
	}
}
