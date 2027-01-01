package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

var (
	_ principal.AgentStore = (*Store)(nil)
	_ agent.ConnectStore   = (*Store)(nil)
)

// CreateAgentRecord implements principal.AgentStore: it stores the
// principal p of the kind agent, the record and each sponsor in one
// transaction, with one audit entry, and reads each sponsor in that
// transaction. A failure at any step rolls back all of them.
func (s *Store) CreateAgentRecord(
	ctx context.Context,
	p principal.Principal,
	sponsors []principal.AgentSponsor,
	record principal.AgentRecord,
	e audit.Entry,
) error {
	if err := checkAgentWrite(p, sponsors, record); err != nil {
		return err
	}

	return s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		return insertAgentRecordTx(ctx, q, p, sponsors, record)
	})
}

// GetAgentRecord implements principal.AgentStore.
func (s *Store) GetAgentRecord(
	ctx context.Context, principalID string,
) (principal.AgentRecord, []principal.AgentSponsor, error) {
	row, err := s.queries.GetAgentRecord(ctx, principalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return principal.AgentRecord{}, nil, principal.ErrNotFound
	}

	if err != nil {
		return principal.AgentRecord{}, nil, fmt.Errorf("select agent record: %w", err)
	}

	rows, err := s.queries.ListAgentSponsors(ctx, principalID)
	if err != nil {
		return principal.AgentRecord{}, nil, fmt.Errorf("select agent sponsors: %w", err)
	}

	sponsors := make([]principal.AgentSponsor, 0, len(rows))
	for _, r := range rows {
		sponsors = append(sponsors, agentSponsorOf(r))
	}

	return agentRecordOf(row), sponsors, nil
}

// ConnectModel implements agent.ConnectStore: it writes the principal row,
// the sponsor rows, the agent record (only when none exists), each ceiling
// grant with its fence check, the grant check read INSIDE the same
// transaction, and one audit entry for each write, in ONE transaction. A
// failure at any step rolls back all of them.
func (s *Store) ConnectModel(ctx context.Context, w agent.ConnectWrite) error {
	if _, err := connectFences(w); err != nil {
		return err
	}

	// The lock of the scope @server comes first: runServerAuditTx takes it
	// as the first statement of the transaction, before the writes, so the
	// appends of @server form one sequence. Each namespace grant then holds
	// its namespace row FOR UPDATE in checkGrantFence.
	return runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		return connectRows(ctx, tx, w)
	})
}

// connectRows writes every row of the connect with q, in order: the
// principal, the sponsors, the record, the grants with their checks, and the
// audit entries.
func connectRows(ctx context.Context, tx serverAuditTx, w agent.ConnectWrite) error {
	q := tx.q
	p := w.Principal()
	sponsors := w.Sponsors()

	// Defense in depth: NewConnectWrite checks the principal and the
	// sponsors, and the service builds the write from the caller. This check
	// stays so that a write that skips the constructor (a zero ConnectWrite)
	// stores no row; it does not rely on the constructor or on the service.
	if err := checkConnectWrite(p, sponsors); err != nil {
		return err
	}

	if err := insertConnectPrincipal(ctx, q, p); err != nil {
		return err
	}

	entries := w.Entries()

	if err := checkSponsors(ctx, q, sponsors); err != nil {
		return err
	}

	if err := insertConnectAgentRecord(ctx, q, p, sponsors, connectAt(entries)); err != nil {
		return err
	}

	grants := w.Grants()
	locks := make(map[namespace.Name]auditlock.Tx, len(grants))

	for i := range grants {
		locked, err := writeConnectGrant(ctx, tx, grants[i])
		if err != nil {
			return err
		}

		locks[grants[i].Grant.Object.Namespace()] = locked
	}

	for i := range entries {
		// An entry of the scope @server needs the locked transaction. An entry
		// of a namespace needs the lock that the check of its grant took.
		var srv *serverAuditTx
		if entries[i].Namespace == audit.ServerScope {
			srv = &tx
		}

		if _, err := appendAnyEntry(ctx, locks[entries[i].Namespace], srv, entries[i]); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// insertConnectPrincipal inserts p and maps a taken ID or subject to the
// connect refusal.
func insertConnectPrincipal(ctx context.Context, q *db.Queries, p principal.Principal) error {
	if err := insertPrincipal(ctx, q, p); err != nil {
		// The service returns nil when the record exists, so a second
		// connect writes nothing. This mapping stays so that a connect
		// that races another still makes no second record.
		if errors.Is(err, principal.ErrAlreadyExists) {
			return agent.ErrConnectSubjectTaken
		}

		return err
	}

	return nil
}

// insertConnectAgentRecord writes the record of p and each sponsor. The
// first sponsor is the creator: the adapter records it as the creator of the
// record and as the adder of each sponsor, so every reference is a stable ID.
func insertConnectAgentRecord(
	ctx context.Context, q *db.Queries, p principal.Principal, sponsors []string, at time.Time,
) error {
	record := principal.AgentRecord{
		PrincipalID:     p.ID,
		FallbackGroupID: "",
		CreatorID:       sponsors[0],
		CreatedAt:       at,
	}

	rows := make([]principal.AgentSponsor, 0, len(sponsors))
	for _, id := range sponsors {
		rows = append(rows, principal.AgentSponsor{
			PrincipalID: p.ID,
			SponsorID:   id,
			AddedBy:     sponsors[0],
			AddedAt:     at,
		})
	}

	return insertAgentRecord(ctx, q, p, rows, record)
}

// writeConnectGrant checks the fence and the rule of one ceiling grant in
// the transaction, then inserts the grant. It returns the audit lock of the
// namespace of the grant.
func writeConnectGrant(ctx context.Context, tx serverAuditTx, gw agent.GrantWrite) (auditlock.Tx, error) {
	var none auditlock.Tx

	q := tx.q

	locked, err := checkGrantFence(ctx, tx.open, gw)
	if err != nil {
		return none, err
	}

	if err := runCheck(ctx, q, gw.Check); err != nil {
		return none, fmt.Errorf("%w: %w", agent.ErrConnectGrantRefused, err)
	}

	if err := insertGrant(ctx, q, gw.Grant); err != nil {
		return none, fmt.Errorf("insert ceiling grant: %w", err)
	}

	return locked, nil
}

// connectFences checks the entries of the write before the transaction: an
// entry of the scope @server passes, and an entry of a namespace passes
// when a ceiling grant on that namespace carries its fence. It returns the
// fence of each grant namespace. An entry that fails validation or names
// another scope changes nothing, also when a fence is stale.
func connectFences(w agent.ConnectWrite) (map[string]namespace.Fence, error) {
	fences, err := grantFences(w)
	if err != nil {
		return nil, err
	}

	if err := checkEntryFences(w.Entries(), fences); err != nil {
		return nil, err
	}

	return fences, nil
}

// grantFences checks the fence of each ceiling grant of the write and
// returns the fence of each grant namespace.
func grantFences(w agent.ConnectWrite) (map[string]namespace.Fence, error) {
	grants := w.Grants()

	fences := map[string]namespace.Fence{}

	for i := range grants {
		gw := &grants[i]

		ns := gw.Grant.Object.Namespace()
		if ns == "" {
			if gw.Fence != (namespace.Fence{Namespace: "", FailoverVersion: 0}) {
				return nil, fmt.Errorf(
					"%w: a grant on the installation takes no fence",
					access.ErrInvalid,
				)
			}

			continue
		}

		if gw.Fence.Namespace != ns {
			return nil, fmt.Errorf(
				"%w: the fence names %q, the grant is in %q",
				access.ErrInvalid, gw.Fence.Namespace, ns,
			)
		}

		fences[ns.String()] = gw.Fence
	}

	return fences, nil
}

// checkEntryFences checks each audit entry of the write against the fence of
// its scope.
func checkEntryFences(entries []audit.Entry, fences map[string]namespace.Fence) error {
	for i := range entries {
		e := &entries[i]

		if e.Namespace == audit.ServerScope {
			if err := validServerEntry(*e); err != nil {
				return err
			}

			continue
		}

		// Defense in depth: checkFencedEntry refuses this entry too, because
		// the zero fence names no namespace. This check stays so that a
		// change to checkFencedEntry never lets an entry on a namespace that
		// no grant names through.
		fence, ok := fences[e.Namespace.String()]
		if !ok {
			return fmt.Errorf(
				"%w: the entry names %q, which no ceiling grant names",
				audit.ErrInvalidEntry, e.Namespace,
			)
		}

		if err := checkFencedEntry(fence, *e); err != nil {
			return err
		}
	}

	return nil
}

// checkGrantFence checks the fence of one ceiling grant in the transaction
// of the connect, holding the namespace row FOR UPDATE: the zero fence on
// the installation, and the failover version of the namespace otherwise. A
// stale fence stores no row. It returns the lock that it took, and no lock for
// the installation.
func checkGrantFence(ctx context.Context, open auditlock.Open, gw agent.GrantWrite) (auditlock.Tx, error) {
	var none auditlock.Tx

	ns := gw.Grant.Object.Namespace()
	if ns == "" {
		return none, nil
	}

	// Defense in depth: connectFences checked the fence against the grant
	// before the transaction. This check stays so that a change under the
	// connect rolls it back.
	locked, err := auditlock.Fence(ctx, open, gw.Fence)
	if errors.Is(err, namespace.ErrNotFound) || errors.Is(err, namespace.ErrFenced) {
		return none, agent.ErrConnectFenceStale
	}

	return locked, err
}

// checkConnectWrite runs the checks of checkAgentWrite on the principal and
// the sponsor IDs of a connect write, before any insert: the kind agent and
// the subject of the agent, 1 to 5 sponsors, and no repeat.
func checkConnectWrite(p principal.Principal, sponsors []string) error {
	rows := make([]principal.AgentSponsor, 0, len(sponsors))
	for _, id := range sponsors {
		rows = append(rows, principal.AgentSponsor{
			PrincipalID: p.ID, SponsorID: id, AddedBy: "", AddedAt: time.Time{},
		})
	}

	record := principal.AgentRecord{
		PrincipalID: p.ID, FallbackGroupID: "", CreatorID: "", CreatedAt: time.Time{},
	}

	return checkAgentWrite(p, rows, record)
}

// checkAgentWrite checks the agent write of the service again, so that a
// caller that skips the service cannot store it: 1 to 5 sponsors, no
// repeat, and the record of the principal.
func checkAgentWrite(
	p principal.Principal, sponsors []principal.AgentSponsor, record principal.AgentRecord,
) error {
	// Defense in depth: CreatePrincipal refuses the kind agent and
	// ValidateSubject refuses the subject dusty for any other kind. This
	// check stays so that a caller that reaches this function alone cannot
	// store a principal of another kind or subject as an agent record.
	if p.Kind != principal.KindAgent || p.Subject != principal.AgentSubject {
		return fmt.Errorf(
			"%w: the agent record names the subject %q of the kind %q",
			principal.ErrInvalid, p.Subject, p.Kind,
		)
	}

	if len(sponsors) < 1 || len(sponsors) > 5 {
		return fmt.Errorf("%w: the agent names %d sponsors, want 1 to 5", principal.ErrInvalid, len(sponsors))
	}

	// Defense in depth: the service and the port adapter reject a sponsor
	// list that repeats a sponsor. This check stays so that a caller that
	// reaches this function alone cannot store a repeated sponsor; it does
	// not rely on the PRIMARY KEY of agent_sponsor.
	seen := map[string]bool{}

	for _, sp := range sponsors {
		if seen[sp.SponsorID] {
			return fmt.Errorf("%w: the sponsor %q is repeated", principal.ErrInvalid, sp.SponsorID)
		}

		seen[sp.SponsorID] = true

		if sp.PrincipalID != p.ID || sp.PrincipalID != record.PrincipalID {
			return fmt.Errorf("%w: the sponsor names another record", principal.ErrInvalid)
		}
	}

	return nil
}

// insertAgentRecordTx inserts the principal p, the record and each sponsor
// with q. It returns principal.ErrAlreadyExists when the ID or the subject
// is taken, or when the agent record exists, and agent.ErrConnectSponsorInvalid
// (with principal.ErrInvalid) when a sponsor is not a person that is not
// disabled.
func insertAgentRecordTx(
	ctx context.Context,
	q *db.Queries,
	p principal.Principal,
	sponsors []principal.AgentSponsor,
	record principal.AgentRecord,
) error {
	if err := insertPrincipal(ctx, q, p); err != nil {
		return err
	}

	if err := checkSponsors(ctx, q, sponsorIDs(sponsors)); err != nil {
		return err
	}

	return insertAgentRecord(ctx, q, p, sponsors, record)
}

// sponsorIDs returns the sponsor IDs of sponsors.
func sponsorIDs(sponsors []principal.AgentSponsor) []string {
	ids := make([]string, 0, len(sponsors))
	for _, sp := range sponsors {
		ids = append(ids, sp.SponsorID)
	}

	return ids
}

// sponsorHelp ends each refusal of a sponsor with the one command that helps.
const sponsorHelp = "Send a person ID with GET /api/server/principals?kind=person"

// checkSponsors reads each sponsor in the transaction of the write: a
// sponsor is a person that is not disabled. It returns
// agent.ErrConnectSponsorInvalid, which wraps principal.ErrInvalid too, and
// the check of the service stays its first layer.
func checkSponsors(ctx context.Context, q *db.Queries, sponsors []string) error {
	for _, id := range sponsors {
		row, err := q.GetAgentSponsorCheck(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %w: the sponsor is not a principal that exists. "+sponsorHelp,
				agent.ErrConnectSponsorInvalid, principal.ErrInvalid)
		}

		if err != nil {
			return fmt.Errorf("select sponsor: %w", err)
		}

		// Defense in depth: the service validates the sponsors too; this
		// check stays so that a caller that skips the service cannot make
		// a service principal or a disabled person a sponsor.
		if principal.Kind(row.Kind) != principal.KindPerson || row.DisabledAtMs.Valid {
			return fmt.Errorf("%w: %w: the sponsor is not a person that is not disabled. "+sponsorHelp,
				agent.ErrConnectSponsorInvalid, principal.ErrInvalid)
		}
	}

	return nil
}

// insertAgentRecord inserts the record and each sponsor of the principal p
// with q: the fallback group, the creator and the adder of each sponsor
// come from the caller, so every reference is a stable ID.
func insertAgentRecord(
	ctx context.Context,
	q *db.Queries,
	p principal.Principal,
	sponsors []principal.AgentSponsor,
	record principal.AgentRecord,
) error {
	n, err := q.CreateAgentRecord(ctx, db.CreateAgentRecordParams{
		PrincipalID:     p.ID,
		FallbackGroupID: record.FallbackGroupID,
		CreatorID:       record.CreatorID,
		CreatedAtMs:     codec.Millis(record.CreatedAt),
	})
	if err != nil {
		return fmt.Errorf("insert agent record: %w", err)
	}

	if n == 0 {
		return principal.ErrAlreadyExists
	}

	for _, sp := range sponsors {
		n, err := q.CreateAgentSponsor(ctx, db.CreateAgentSponsorParams{
			PrincipalID: p.ID,
			SponsorID:   sp.SponsorID,
			AddedBy:     sp.AddedBy,
			AddedAtMs:   codec.Millis(sp.AddedAt),
		})
		if err != nil {
			return fmt.Errorf("insert agent sponsor: %w", err)
		}

		if n == 0 {
			return principal.ErrAlreadyExists
		}
	}

	return nil
}

// connectAt returns the time of the principal entry of the write: the
// entries are one for the principal, one for the agent record, one for each
// sponsor and one for each grant, in that order.
func connectAt(entries []audit.Entry) time.Time {
	if len(entries) == 0 {
		return time.Time{}
	}

	return entries[0].At
}

// agentRecordOf converts a record row into a principal.AgentRecord.
func agentRecordOf(row db.AgentRecord) principal.AgentRecord {
	return principal.AgentRecord{
		PrincipalID:     row.PrincipalID,
		FallbackGroupID: row.FallbackGroupID,
		CreatorID:       row.CreatorID,
		CreatedAt:       codec.FromMillis(row.CreatedAtMs),
	}
}

// agentSponsorOf converts a sponsor row into a principal.AgentSponsor.
func agentSponsorOf(row db.AgentSponsor) principal.AgentSponsor {
	return principal.AgentSponsor{
		PrincipalID: row.PrincipalID,
		SponsorID:   row.SponsorID,
		AddedBy:     row.AddedBy,
		AddedAt:     codec.FromMillis(row.AddedAtMs),
	}
}
