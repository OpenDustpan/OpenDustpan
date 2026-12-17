package postgres

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/inventory"
)

// unitPageColumns are the columns of ListInventory for one page of units.
const unitPageColumns = `SELECT i.namespace, i.tool, i.name, i.unit_id, i.display_name, i.last_changed_ms, i.status,
       i.resource_count, i.lock_holder, i.lock_since_ms, i.lock_operation,
       i.last_release_lock_id, i.last_release_holder, i.last_release_by, i.last_release_kind,
       i.last_release_at_ms,
       COALESCE(c.name, '') AS collection,
       ul.holder, ul.reason, ul.since_ms,
       cl.holder, cl.reason, cl.since_ms,
       nl.holder, nl.reason, nl.since_ms,
       CAST(COALESCE(w.running_since_ms, 0) AS bigint) AS running_since_ms,
       CAST(w.running_since_ms IS NOT NULL AS INTEGER) AS has_running,
       CAST(COALESCE(w.queued_since_ms, 0) AS bigint) AS queued_since_ms,
       CAST(COALESCE(w.approval_since_ms, 0) AS bigint) AS approval_since_ms,
       CAST(w.queued_since_ms IS NOT NULL AS INTEGER) AS has_queued,
       CAST(w.approval_since_ms IS NOT NULL AS INTEGER) AS has_approval,
       COALESCE(ns.id, '') AS unit_namespace_id,
       COALESCE(w.namespace_id, '') AS wait_namespace_id`

// unitPageJoins are the joins of ListInventory after the table of the units.
// The namespace manual lock is the same for each unit of the page, so the
// statement reads it once and not once for each row.
const unitPageJoins = `
LEFT JOIN namespaces AS ns ON ns.name = i.namespace
LEFT JOIN collection_members AS m ON m.unit_id = i.unit_id
LEFT JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
LEFT JOIN manual_locks AS ul ON ul.kind = 'unit' AND ul.object_id = i.unit_id
LEFT JOIN manual_locks AS cl ON cl.kind = 'collection' AND cl.object_id = c.id
LEFT JOIN (
    SELECT l.holder, l.reason, l.since_ms
    FROM namespaces AS n
    JOIN manual_locks AS l ON l.kind = 'namespace' AND l.object_id = n.id
    WHERE n.name = $1
) AS nl ON TRUE
LEFT JOIN (
    SELECT j.namespace_id, j.unit_id,
           CAST(MIN(CASE WHEN op.id IS NOT NULL THEN j.state_changed_at_ms END) AS bigint) AS running_since_ms,
           CAST(MIN(CASE WHEN j.state = 'queued' THEN j.state_changed_at_ms END) AS bigint) AS queued_since_ms,
           CAST(MIN(CASE WHEN j.state = 'awaiting-approval' THEN j.state_changed_at_ms END) AS bigint) AS approval_since_ms
    FROM jobs AS j
    -- Running needs a live claim of the current phase: the job runs, its
    -- operation runs, a runner owns the claim and the claim has not expired.
    -- Defense in depth: each of these checks stops a stale running state
    -- alone, so that a change of one check cannot skip the others.
    -- Defense in depth: the start key binds the operation to this job and its
    -- current phase, in the format of job.PhaseKey, and not only the
    -- operation ID that the job row names. The namespace binding is
    -- transitive: the start key binds the operation to this job row, and the
    -- namespace guards of the job read bind the job row to the namespace of
    -- the unit.
    LEFT JOIN durable_operations AS op ON j.state = 'running' AND op.id = j.current_operation
      AND op.start_key = j.id || '/' || CAST(j.current_phase AS text)
      AND op.state = 'running' AND op.claim_owner <> ''
      AND op.claim_expires_at_ms > FLOOR(EXTRACT(EPOCH FROM statement_timestamp()) * 1000)::bigint
    -- Defense in depth: the join below binds each job group to the namespace
    -- of its unit, and the adapter refuses a job group of another namespace.
    -- This filter stays so that a change of the join cannot skip it.
    WHERE j.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = $1)
      AND j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired')
      AND j.state IN ('queued', 'awaiting-approval', 'running')
    GROUP BY j.namespace_id, j.unit_id
    -- Defense in depth: the join binds the job group to the namespace of its
    -- unit. The subquery keeps the jobs of one namespace, and the adapter
    -- refuses a job group of another namespace. The binding stays so that a
    -- change of the subquery cannot skip it.
) AS w ON w.namespace_id = ns.id AND w.unit_id = i.unit_id
WHERE `

// namespaceLockedQuery reads whether a manual lock covers the namespace, so
// that each unit of it has the locked state.
const namespaceLockedQuery = `SELECT EXISTS (
    SELECT 1 FROM manual_locks AS l JOIN namespaces AS n ON l.kind = 'namespace' AND l.object_id = n.id
    WHERE n.name = $1)`

// unitLockedFilter keeps the units that have the locked state when no manual
// lock covers the namespace: a lock, as inventoryLock reads it, or a manual
// lock on the unit or on its collection. It reads the sources of the lock
// first, so the cost follows the count of locked units and not the count of
// units. The partial index inventory_locked serves the first source. Its
// predicate is the lock test of the first source.
const unitLockedFilter = `i.unit_id IN (
    SELECT li.unit_id FROM inventory AS li
    WHERE li.namespace = $1
      AND (COALESCE(li.lock_holder, '') <> '' OR li.lock_since_ms IS NOT NULL OR COALESCE(li.lock_operation, '') <> '')
    UNION
    SELECT ul2.object_id FROM manual_locks AS ul2 WHERE ul2.namespace = $1 AND ul2.kind = 'unit'
    UNION
    SELECT cm.unit_id
    FROM manual_locks AS cl2
    JOIN collections AS cc ON cc.id = cl2.object_id
    JOIN collection_members AS cm ON cm.namespace = cc.namespace AND cm.collection_key = cc.name_key
    WHERE cl2.namespace = $1 AND cl2.kind = 'collection')`

// QueryUnits implements inventory.UnitQuerier with one page query and one
// label query for the units of the page. The filters are in the WHERE clause,
// so the statement reads only the rows of the page and the rows that the
// filters skip.
func (s *Store) QueryUnits(ctx context.Context, q inventory.UnitQuery) ([]inventory.Entry, error) {
	if q.MatchesNothing() {
		return []inventory.Entry{}, nil
	}

	var page []inventory.Entry

	// One snapshot, so that a restore swap between the two statements cannot
	// give the units of one state with the labels of another.
	err := s.inSnapshotConn(ctx, func(tx pgx.Tx) error {
		var nsLocked bool

		if q.RestrictStates && slices.Contains(q.States, inventory.StateLocked) {
			err := statementOf(namespaceLockedQuery).queryRow(ctx, tx, q.Namespace.String()).Scan(&nsLocked)
			if err != nil {
				return fmt.Errorf("select namespace manual lock: %w", err)
			}
		}

		// A manual lock on the namespace locks each unit, so the locked
		// filter keeps them all and needs no source.
		if nsLocked {
			q.RestrictStates = false
		}

		query, args := unitPageQuery(q)

		var err error

		page, err = queryUnitPage(ctx, s.queries.WithTx(tx), tx, query, args)

		return err
	})
	if err != nil {
		return nil, err
	}

	return page, nil
}

// queryUnitPage runs the page statement and the label statement of QueryUnits
// on tx.
func queryUnitPage(ctx context.Context, q *db.Queries, tx pgx.Tx, query string, args []any) ([]inventory.Entry, error) {
	rows, err := statementOf(query).query(ctx, tx, args...)
	if err != nil {
		return nil, fmt.Errorf("select inventory page: %w", err)
	}

	page, err := pgx.CollectRows(rows, scanUnitPageRow)
	if err != nil {
		return nil, fmt.Errorf("read inventory page: %w", err)
	}

	if len(page) == 0 {
		return []inventory.Entry{}, nil
	}

	ids := make([]string, len(page))
	for i := range page {
		ids[i] = page[i].UnitID
	}

	labels, err := q.ListInventoryLabelsOfUnits(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("select inventory page labels: %w", err)
	}

	byUnit := make(map[string]map[string]string, len(page))
	for i := range page {
		byUnit[page[i].UnitID] = map[string]string{}
	}

	for _, l := range labels {
		if m, ok := byUnit[l.UnitID]; ok {
			m[l.LabelKey] = l.LabelValue
		}
	}

	for i := range page {
		page[i].Labels = byUnit[page[i].UnitID]
	}

	return page, nil
}

// unitPageQuery returns the page statement of q and its arguments. Every
// value is a placeholder. The unit ID compares in the "C" collation, the byte
// order of inventory.PageUnits. With no label filter, the index on
// (namespace, unit_id COLLATE "C") of the inventory gives the rows in the page
// order. With a label filter, the first label drives the read: the index on
// (namespace, label_key, label_value, unit_id COLLATE "C") of the labels gives
// the units with the label in the page order. The statement checks the other
// labels on each of these units, so when the other labels match few or none of
// them, a page can read every unit that has the first label.
func unitPageQuery(q inventory.UnitQuery) (string, []any) {
	var b strings.Builder

	args := []any{q.Namespace.String(), q.After}
	labels := q.Labels
	order := "i.unit_id"

	b.WriteString(unitPageColumns)

	if len(labels) > 0 {
		args = append(args, labels[0].Key, labels[0].Value)
		order = "lb0.unit_id"

		b.WriteString("\nFROM inventory_labels AS lb0\nJOIN inventory AS i ON i.unit_id = lb0.unit_id")
		b.WriteString(unitPageJoins)
		b.WriteString(`lb0.namespace = $1 AND lb0.label_key = $3 AND lb0.label_value = $4
    AND lb0.unit_id COLLATE "C" > $2 AND i.namespace = $1`)

		labels = labels[1:]
	} else {
		b.WriteString("\nFROM inventory AS i")
		b.WriteString(unitPageJoins)
		b.WriteString(`i.namespace = $1 AND i.unit_id COLLATE "C" > $2`)
	}

	for _, l := range labels {
		args = append(args, l.Key, l.Value)
		fmt.Fprintf(&b, ` AND EXISTS (SELECT 1 FROM inventory_labels AS lb
    WHERE lb.unit_id = i.unit_id AND lb.label_key = $%d AND lb.label_value = $%d)`, len(args)-1, len(args))
	}

	if q.RestrictUnits {
		tools := make([]string, len(q.Units))
		names := make([]string, len(q.Units))

		for i, u := range q.Units {
			tools[i], names[i] = u.Tool, u.Name
		}

		args = append(args, tools, names)
		fmt.Fprintf(
			&b,
			` AND (i.tool, i.name) IN (SELECT u.tool, u.name FROM unnest($%d::text[], $%d::text[]) AS u (tool, name))`,
			len(args)-1,
			len(args),
		)
	}

	if q.RestrictStates {
		b.WriteString(unitStateFilter(q.States))
	}

	args = append(args, q.PageLimit())
	fmt.Fprintf(&b, ` ORDER BY %s COLLATE "C" LIMIT $%d`, order, len(args))

	return b.String(), args
}

// scanUnitPageRow reads one row of the page statement into an entry with no
// labels.
func scanUnitPageRow(row pgx.CollectableRow) (inventory.Entry, error) {
	var r db.ListInventoryRow

	err := row.Scan(
		&r.Namespace, &r.Tool, &r.Name, &r.UnitID, &r.DisplayName, &r.LastChangedMs, &r.Status,
		&r.ResourceCount, &r.LockHolder, &r.LockSinceMs, &r.LockOperation,
		&r.LastReleaseLockID, &r.LastReleaseHolder, &r.LastReleaseBy, &r.LastReleaseKind, &r.LastReleaseAtMs,
		&r.Collection,
		&r.UnitManualHolder, &r.UnitManualReason, &r.UnitManualSinceMs,
		&r.CollectionManualHolder, &r.CollectionManualReason, &r.CollectionManualSinceMs,
		&r.NamespaceManualHolder, &r.NamespaceManualReason, &r.NamespaceManualSinceMs,
		&r.RunningSinceMs, &r.HasRunning,
		&r.QueuedSinceMs, &r.ApprovalSinceMs, &r.HasQueued, &r.HasApproval,
		&r.UnitNamespaceID, &r.WaitNamespaceID,
	)
	if err != nil {
		return inventory.Entry{}, fmt.Errorf("scan inventory page row: %w", err)
	}

	return inventoryEntry(&r)
}

// unitStateFilter joins the supported states with OR before the page limit.
// A job belongs to both the stable unit ID and the current namespace ID.
func unitStateFilter(states []inventory.State) string {
	var terms []string
	if slices.Contains(states, inventory.StateLocked) {
		terms = append(terms, unitLockedFilter)
	}
	if slices.Contains(states, inventory.StateRunning) {
		terms = append(terms, "w.running_since_ms IS NOT NULL")
	}
	if slices.Contains(states, inventory.StateQueued) {
		terms = append(terms, "w.queued_since_ms IS NOT NULL")
	}
	if slices.Contains(states, inventory.StateAwaitingApproval) {
		terms = append(terms, "w.approval_since_ms IS NOT NULL")
	}

	return " AND (" + strings.Join(terms, " OR ") + ")"
}
