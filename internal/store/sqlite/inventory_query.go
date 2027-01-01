package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/inventory"
)

// unitPageColumns are the columns of ListInventory for one page of units.
const unitPageColumns = `SELECT i.namespace, i.tool, i.name, i.unit_id, i.display_name, i.last_changed_ms, i.status,
       i.resource_count, i.lock_holder, i.lock_since_ms, i.lock_operation,
       i.last_release_lock_id, i.last_release_holder, i.last_release_by, i.last_release_kind,
       i.last_release_at_ms,
       COALESCE(c.name, '') AS collection,
       ul.holder, ul.reason, ul.since_ms,
       cl.holder, cl.reason, cl.since_ms, COALESCE(c.id, '') AS collection_id,
       nl.holder, nl.reason, nl.since_ms,
       CAST(COALESCE(w.running_since_ms, 0) AS INTEGER) AS running_since_ms,
       CAST(w.running_since_ms IS NOT NULL AS INTEGER) AS has_running,
       CAST(COALESCE(w.queued_since_ms, 0) AS INTEGER) AS queued_since_ms,
       CAST(COALESCE(w.approval_since_ms, 0) AS INTEGER) AS approval_since_ms,
       CAST(w.queued_since_ms IS NOT NULL AS INTEGER) AS has_queued,
       CAST(w.approval_since_ms IS NOT NULL AS INTEGER) AS has_approval,
       COALESCE(ns.id, '') AS unit_namespace_id,
       COALESCE(w.namespace_id, '') AS wait_namespace_id`

// unitPageJoins are the joins of ListInventory after the table of the units.
// The namespace manual lock is the same for each unit of the page, so the
// statement reads it once and not once for each row. Its argument is the
// namespace.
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
    WHERE n.name = ?
) AS nl ON 1
LEFT JOIN (
    SELECT j.namespace_id, j.unit_id,
           CAST(MIN(CASE WHEN op.id IS NOT NULL THEN j.state_changed_at_ms END) AS INTEGER) AS running_since_ms,
           CAST(MIN(CASE WHEN j.state = 'queued' THEN j.state_changed_at_ms END) AS INTEGER) AS queued_since_ms,
           CAST(MIN(CASE WHEN j.state = 'awaiting-approval' THEN j.state_changed_at_ms END) AS INTEGER) AS approval_since_ms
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
      AND op.start_key = j.id || '/' || CAST(j.current_phase AS TEXT)
      AND op.state = 'running' AND op.claim_owner <> ''
      AND op.claim_expires_at_ms > CAST(strftime('%s', 'now') AS INTEGER) * 1000
          + CAST(substr(strftime('%f', 'now'), 4, 3) AS INTEGER)
    -- Defense in depth: the join below binds each job group to the namespace
    -- of its unit, and the adapter refuses a job group of another namespace.
    -- This filter stays so that a change of the join cannot skip it.
    WHERE j.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = ?1)
      AND j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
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
    WHERE n.name = ?)`

// unitLockedFilter keeps the units that have the locked state when no manual
// lock covers the namespace: a lock, as inventoryLock reads it, or a manual
// lock on the unit or on its collection. It reads the sources of the lock
// first, so the cost follows the count of locked units and not the count of
// units. The partial index inventory_locked serves the first source. Its
// predicate is the lock test of the first source. Its three arguments are the
// namespace.
const unitLockedFilter = `i.unit_id IN (
    SELECT li.unit_id FROM inventory AS li
    WHERE li.namespace = ?
      AND (COALESCE(li.lock_holder, '') <> '' OR li.lock_since_ms IS NOT NULL OR COALESCE(li.lock_operation, '') <> '')
    UNION
    SELECT ul2.object_id FROM manual_locks AS ul2 WHERE ul2.namespace = ? AND ul2.kind = 'unit'
    UNION
    SELECT cm.unit_id
    FROM manual_locks AS cl2
    JOIN collections AS cc ON cc.id = cl2.object_id
    JOIN collection_members AS cm ON cm.namespace = cc.namespace AND cm.collection_key = cc.name_key
    WHERE cl2.namespace = ? AND cl2.kind = 'collection')`

// QueryUnits implements inventory.UnitQuerier with one page query and one
// label query for the units of the page, in one read transaction. The filters
// are in the WHERE clause, so the statement reads only the rows of the page
// and the rows that the filters skip.
func (s *Store) QueryUnits(ctx context.Context, q inventory.UnitQuery) ([]inventory.Entry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if q.MatchesNothing() {
		return []inventory.Entry{}, nil
	}

	tx, err := s.conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelDefault, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin read transaction: %w", err)
	}

	page, err := s.queryUnitPage(ctx, tx, q)
	if err != nil {
		return nil, errors.Join(err, rollback(tx))
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit read transaction: %w", err)
	}

	return page, nil
}

// queryUnitPage reads the page of q and its labels in tx, so the labels
// belong to the same state as the rows that the label filter selected.
func (s *Store) queryUnitPage(ctx context.Context, tx *sql.Tx, q inventory.UnitQuery) ([]inventory.Entry, error) {
	nsLocked, err := namespaceLocked(ctx, tx, q)
	if err != nil {
		return nil, err
	}

	// A manual lock on the namespace locks each unit, so the locked filter
	// keeps them all and needs no source.
	if nsLocked {
		q.RestrictStates = false
	}

	query, args := unitPageQuery(q)

	rows, err := statementOf(query).query(ctx, tx, args...)
	if err != nil {
		return nil, fmt.Errorf("select inventory page: %w", err)
	}

	page, err := scanUnitPage(rows)
	if err != nil {
		return nil, err
	}

	if len(page) == 0 {
		return page, nil
	}

	if s.betweenPageReads != nil {
		s.betweenPageReads(ctx)
	}

	ids := make([]string, len(page))
	byUnit := make(map[string]map[string]string, len(page))

	for i := range page {
		ids[i] = page[i].UnitID
		byUnit[page[i].UnitID] = map[string]string{}
	}

	labels, err := s.queries.WithTx(tx).ListInventoryLabelsOfUnits(ctx, db.ListInventoryLabelsOfUnitsParams{
		Namespace: q.Namespace.String(), UnitIds: ids,
	})
	if err != nil {
		return nil, fmt.Errorf("select inventory page labels: %w", err)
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

// namespaceLocked reports whether q has the locked filter and a manual lock
// covers its namespace.
func namespaceLocked(ctx context.Context, tx *sql.Tx, q inventory.UnitQuery) (bool, error) {
	if !q.RestrictStates || !slices.Contains(q.States, inventory.StateLocked) {
		return false, nil
	}

	locked := false

	if err := statementOf(namespaceLockedQuery).queryRow(ctx, tx, q.Namespace.String()).Scan(&locked); err != nil {
		return false, fmt.Errorf("select namespace manual lock: %w", err)
	}

	return locked, nil
}

// unitPageQuery returns the page statement of q and its arguments. Every
// value is a placeholder. The unit ID compares in the BINARY collation, the
// byte order of inventory.PageUnits. With no label filter, the index on
// (namespace, unit_id) of the inventory gives the rows in the page order.
// With a label filter, the first label drives the read: the index on
// (namespace, label_key, label_value, unit_id) of the labels gives the units
// with the label in the page order. The statement checks the other labels on
// each of these units, so when the other labels match few or none of them, a
// page can read every unit that has the first label.
func unitPageQuery(q inventory.UnitQuery) (string, []any) {
	var b strings.Builder

	ns := q.Namespace.String()
	labels := q.Labels
	order := "i.unit_id"

	var args []any

	b.WriteString(unitPageColumns)

	if len(labels) > 0 {
		order = "lb0.unit_id"

		b.WriteString("\nFROM inventory_labels AS lb0\nJOIN inventory AS i ON i.unit_id = lb0.unit_id")
		b.WriteString(unitPageJoins)
		b.WriteString(`lb0.namespace = ? AND lb0.label_key = ? AND lb0.label_value = ?
    AND lb0.unit_id > ? AND i.namespace = ?`)

		args = []any{ns, ns, labels[0].Key, labels[0].Value, q.After, ns}
		labels = labels[1:]
	} else {
		b.WriteString("\nFROM inventory AS i")
		b.WriteString(unitPageJoins)
		b.WriteString("i.namespace = ? AND i.unit_id > ?")

		args = []any{ns, ns, q.After}
	}

	for _, l := range labels {
		// Defense in depth: the first label and the returned labels are scoped
		// separately. A damaged row must not satisfy a later filter by unit ID alone.
		b.WriteString(` AND EXISTS (SELECT 1 FROM inventory_labels AS lb
    WHERE lb.unit_id = i.unit_id AND lb.namespace = i.namespace
      AND lb.label_key = ? AND lb.label_value = ?)`)

		args = append(args, l.Key, l.Value)
	}

	if q.RestrictUnits {
		terms := make([]string, len(q.Units))

		for i, u := range q.Units {
			terms[i] = "(i.tool = ? AND i.name = ?)"
			args = append(args, u.Tool, u.Name)
		}

		b.WriteString(" AND (" + strings.Join(terms, " OR ") + ")")
	}

	if q.RestrictStates {
		b.WriteString(unitStateFilter(q.States))
		if slices.Contains(q.States, inventory.StateLocked) {
			args = append(args, ns, ns, ns)
		}
	}

	b.WriteString(" ORDER BY " + order + " LIMIT ?")

	args = append(args, q.PageLimit())

	return b.String(), args
}

// scanUnitPage reads every row of the page statement into entries with no
// labels, and closes rows.
func scanUnitPage(rows *sql.Rows) ([]inventory.Entry, error) {
	out, err := readUnitPage(rows)
	closeErr := rows.Close()

	if err != nil {
		return nil, err
	}

	if closeErr != nil {
		return nil, fmt.Errorf("close inventory page: %w", closeErr)
	}

	return out, nil
}

// readUnitPage reads every row of the page statement into entries with no
// labels.
func readUnitPage(rows *sql.Rows) ([]inventory.Entry, error) {
	out := []inventory.Entry{}

	for rows.Next() {
		var r db.ListInventoryRow

		err := rows.Scan(
			&r.Namespace, &r.Tool, &r.Name, &r.UnitID, &r.DisplayName, &r.LastChangedMs, &r.Status,
			&r.ResourceCount, &r.LockHolder, &r.LockSinceMs, &r.LockOperation,
			&r.LastReleaseLockID, &r.LastReleaseHolder, &r.LastReleaseBy, &r.LastReleaseKind, &r.LastReleaseAtMs,
			&r.Collection,
			&r.UnitManualHolder, &r.UnitManualReason, &r.UnitManualSinceMs,
			&r.CollectionManualHolder, &r.CollectionManualReason, &r.CollectionManualSinceMs, &r.CollectionID,
			&r.NamespaceManualHolder, &r.NamespaceManualReason, &r.NamespaceManualSinceMs,
			&r.RunningSinceMs, &r.HasRunning,
			&r.QueuedSinceMs, &r.ApprovalSinceMs, &r.HasQueued, &r.HasApproval,
			&r.UnitNamespaceID, &r.WaitNamespaceID,
		)
		if err != nil {
			return nil, fmt.Errorf("scan inventory page row: %w", err)
		}

		entry, err := inventoryEntry(&r)
		if err != nil {
			return nil, err
		}

		out = append(out, entry)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read inventory page: %w", err)
	}

	return out, nil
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
	if slices.Contains(states, inventory.StateNotStored) {
		terms = append(terms, "EXISTS (SELECT 1 FROM change_holds AS ch "+
			"WHERE ch.unit_id = i.unit_id AND ch.namespace_id = ns.id AND ch.ended_at_ms IS NULL "+
			"AND ch.opened_at_ms IS NOT NULL AND ch.open_code IN ('final-state-missing', 'final-state-refused'))")
	}

	return " AND (" + strings.Join(terms, " OR ") + ")"
}
