package postgres

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/pkg/backup"
)

// ApplyStagingKeepingAccess implements backup.AccessKeepingApplier: it keeps
// the current rows of the access tables, replaces the other tables with the
// staged backup, and swaps the schemas in one transaction. A kept grant or
// principal that names a namespace or a unit the staged backup does not hold
// reports ErrRestoreAccessMismatch and changes nothing.
func (s *Store) ApplyStagingKeepingAccess(ctx context.Context) (backup.KeepAccessResult, error) {
	s.stagingMu.Lock()
	defer s.stagingMu.Unlock()

	if s.stagingSchema == "" {
		return backup.KeepAccessResult{}, backup.ErrCorrupt
	}

	plan := swapPlan{
		restore: "",
		staging: s.stagingSchema, previous: "", keepAccess: true, keepSettings: nil, before: nil, after: nil,
	}

	kept, err := s.swapStaging(ctx, plan)
	if err != nil {
		return backup.KeepAccessResult{}, err
	}

	s.stagingSchema = ""

	return kept, nil
}

// keepAccessTx runs the rest of a swap that keeps the access tables, in tx,
// after the swap lock and the check of the dev data: it copies the live
// access tables over the staged ones, checks the kept grants and principals
// against the staged namespaces and units, and swaps the schemas. Principals
// merge by ID: existing ones are updated, extra ones are deleted, and missing
// ones are inserted last. It locks the live access tables first, so a revoke
// between the copy and the swap cannot be lost. It sets kept to the count of
// the expired update leases.
func (s *Store) keepAccessTx(
	ctx context.Context,
	tx pgx.Tx,
	srv serverAuditTx,
	in swapInTarget,
	kept *backup.KeepAccessResult,
) error {
	live, plan := in.live, in.plan

	if err := lockLiveAccessTables(ctx, tx, live); err != nil {
		return err
	}

	if s.keepAccessHook != nil {
		s.keepAccessHook(ctx, tx, live)
	}

	if err := keepAccessTables(ctx, tx, live, plan.staging); err != nil {
		return err
	}

	previous, drop := previousSchema(live, plan.previous)

	return s.swapSchemas(
		ctx,
		tx,
		srv,
		swapNames{restore: plan.restore, live: live, previous: previous, staging: plan.staging, drop: drop},
		kept,
	)
}

// swapSchemas moves the live schema aside, moves the staged schema live,
// drops the old live schema when names.drop says so and the control schema
// of the staging area, and fences the restored namespaces, in tx. It sets
// kept.ExpiredUpdateLeases. The installation, backups and restores tables
// live in the control schema, which the swap never renames.
func (s *Store) swapSchemas(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, names swapNames, kept *backup.KeepAccessResult,
) error {
	live, previous, staging := names.live, names.previous, names.staging

	if _, err := statementOf("ALTER SCHEMA "+pgIdent(live)+" RENAME TO "+pgIdent(previous)).exec(ctx, tx); err != nil {
		return fmt.Errorf("move live schema aside: %w", err)
	}

	if _, err := statementOf("ALTER SCHEMA "+pgIdent(staging)+" RENAME TO "+pgIdent(live)).exec(ctx, tx); err != nil {
		return fmt.Errorf("move staged schema live: %w", err)
	}

	if err := s.keepControlTables(ctx, tx, srv, live, previous); err != nil {
		return err
	}

	if names.drop {
		if _, err := statementOf("DROP SCHEMA "+pgIdent(previous)+" CASCADE").exec(ctx, tx); err != nil {
			return fmt.Errorf("drop previous schema: %w", err)
		}
	}

	stmt := statementOf(
		"DROP SCHEMA IF EXISTS " + pgIdent(staging+"_control") + " CASCADE",
	)

	if _, err := stmt.exec(ctx, tx); err != nil {
		return fmt.Errorf("drop staging control schema: %w", err)
	}

	return fenceRestored(ctx, tx, live, kept)
}

// lockLiveAccessTables locks every live access table in share mode, so no
// concurrent revoke or grant lands between the live snapshot and the swap.
func lockLiveAccessTables(ctx context.Context, tx pgx.Tx, live string) error {
	tables := make([]string, 0, len(backup.AccessTables))
	for _, table := range backup.AccessTables {
		tables = append(tables, pgIdent(live)+"."+pgIdent(table))
	}

	query := "LOCK TABLE " + strings.Join(tables, ", ") + " IN SHARE MODE"
	if _, err := statementOf(query).exec(ctx, tx); err != nil {
		return fmt.Errorf("lock live access tables: %w", backup.ErrExportRead)
	}

	return nil
}

// keepAccessTables replaces the access tables of staging with the live rows.
// Before any write it checks that every kept grant and every kept
// namespace-scoped principal names a namespace and a unit the staged backup
// holds: a mismatch reports ErrRestoreAccessMismatch and changes nothing.
func keepAccessTables(ctx context.Context, tx pgx.Tx, live, staging string) error {
	if err := checkKeptAccessReferences(ctx, tx, live, staging); err != nil {
		return err
	}

	for _, table := range keepClearTables() {
		where, args := keptRows(table, "scope_id")
		clearQuery := "DELETE FROM " + pgIdent(staging) + "." + pgIdent(table) + where
		if _, err := statementOf(clearQuery).exec(ctx, tx, args...); err != nil {
			return fmt.Errorf("clear staged access table %q: %w", table, backup.ErrExportRead)
		}
	}

	if err := copyAccessTable(ctx, tx, live, staging, backup.TablePrincipalGroups); err != nil {
		return keepAccessError("keep staged groups", err)
	}

	// Merge the principals before the child rows are copied: each copied child
	// row names a principal, so the principal row must exist first.
	if err := mergePrincipals(ctx, tx, live, staging); err != nil {
		return err
	}

	for _, table := range keepCopyTables() {
		if err := copyAccessTable(ctx, tx, live, staging, table); err != nil {
			return keepAccessError("keep staged access table "+table, err)
		}
	}

	// A backup carries no recovery code. A swap that keeps the access tables
	// keeps the people and their codes.
	return keepRecoveryCodes(ctx, tx, live, staging)
}

// keptRows returns the condition for the rows of the access table that stay
// live, with its arguments. scope is the column of the scope. The condition is
// empty for a table that stays live as a whole. An installation key that seals
// a value of the backup comes from the backup.
func keptRows(table, scope string) (string, []any) {
	if table != backup.TableInstallationSecretKeys {
		return "", nil
	}

	return " WHERE NOT (" + scope + " = $1 OR starts_with(" + scope + ", $2))",
		[]any{backup.RestoredKeyScope, backup.RestoredKeyScopePrefix}
}

// keepCopyTables lists the access tables that a keep copies wholesale, in
// the order of backup.AccessTables: principal groups first so group members
// keep their parent, then the other children parents before children.
// Principals merge by ID in mergePrincipals instead, so neither list names
// them. The one list decides for both stores: dropping a table from
// backup.AccessTables drops it from the keep on both dialects.
func keepCopyTables() []string {
	out := make([]string, 0, len(backup.AccessTables))

	for _, table := range backup.AccessTables {
		if table == backup.TablePrincipals || table == backup.TablePrincipalGroups {
			continue
		}

		out = append(out, table)
	}

	return out
}

// keepClearTables lists the access tables that a keep clears from the
// staged schema before it reloads them, children before parents so no
// delete breaks a foreign key. agent_sponsor names agent_record, and
// trust_bundle_versions names trust_bundles, so the reverse order of
// backup.AccessTables deletes each child before the table that it names,
// and the members and the mappings of a group before the group. trust_rules
// also names trust_bundles, and there the reverse order holds the parent
// first, so the list moves trust_rules in front of trust_bundles; the list
// of the SQLite adapter holds the reverse order without this move, and
// PostgreSQL checks the foreign key of the rules at the delete, so this
// list cannot drop the bundles while the staged rules still name them.
// Principals merge by ID in mergePrincipals instead, so the list skips
// them, like keepCopyTables: dropping a table from backup.AccessTables
// drops it from the keep on both dialects.
func keepClearTables() []string {
	out := make([]string, 0, len(backup.AccessTables))

	for _, table := range slices.Backward(backup.AccessTables) {
		if table == backup.TablePrincipals || table == backup.TableTrustRules {
			continue
		}

		out = append(out, table)
	}

	// Insert the rules at the place of the bundles, so the rules are cleared
	// immediately before the bundles that they name.
	bundles := slices.Index(out, backup.TableTrustBundles)

	return slices.Insert(out, bundles, backup.TableTrustRules)
}

// copyAccessTable copies every row of table from the live schema into the
// staged schema, naming every column so no query selects star. The source
// table carries the alias src, and every selected column names it: a
// schema-qualified column (live.col) is not valid SQL.
func copyAccessTable(ctx context.Context, tx pgx.Tx, live, staging, table string) error {
	columns, err := tableColumns(ctx, tx, live, table)
	if err != nil {
		return err
	}

	quoted := make([]string, 0, len(columns))
	for _, column := range columns {
		quoted = append(quoted, pgIdent(column))
	}

	from := make([]string, 0, len(columns))
	for _, column := range columns {
		from = append(from, pgIdent("src")+"."+pgIdent(column))
	}

	where, args := keptRows(table, "src.scope_id")
	query := "INSERT INTO " + pgIdent(staging) + "." + pgIdent(table) +
		" (" + strings.Join(quoted, ", ") + ")" +
		" SELECT " + strings.Join(from, ", ") +
		" FROM " + pgIdent(live) + "." + pgIdent(table) + " AS src" + where
	if _, err := statementOf(query).exec(ctx, tx, args...); err != nil {
		return keepAccessError("copy access table "+table, err)
	}

	return nil
}

// checkKeptAccessReferences reports ErrRestoreAccessMismatch when a kept
// current grant names a namespace or a unit the staged backup does not hold,
// or when a kept namespace-scoped principal names a namespace the staged
// backup does not hold. Only current grants and principals count: revoked
// grants and deleted principals are history and need no target.
func checkKeptAccessReferences(ctx context.Context, tx pgx.Tx, live, staging string) error {
	stagedNS, err := stringSet(ctx, tx, "namespaces", "SELECT "+pgIdent("name")+" FROM "+pgIdent(staging)+".namespaces")
	if err != nil {
		return err
	}

	stacks, err := stringSet(ctx, tx, "stacks", "SELECT "+pgIdent("id")+" FROM "+pgIdent(staging)+".stacks")
	if err != nil {
		return err
	}

	workspaces, err := stringSet(ctx, tx, "workspaces", "SELECT "+pgIdent("id")+" FROM "+pgIdent(staging)+".workspaces")
	if err != nil {
		return err
	}

	stagedUnits := map[string]bool{}
	for id := range stacks {
		stagedUnits[id] = true
	}

	for id := range workspaces {
		stagedUnits[id] = true
	}

	stagedNSIDs, err := stringSet(ctx, tx, "namespaces",
		"SELECT "+pgIdent("id")+" FROM "+pgIdent(staging)+".namespaces")
	if err != nil {
		return err
	}

	if err := checkKeptGrants(ctx, tx, live, stagedNS, stagedUnits); err != nil {
		return err
	}

	return checkKeptPrincipals(ctx, tx, live, stagedNSIDs)
}

// stringSet returns the distinct text values of a one-column query over the
// staged what. A failure maps to ErrExportRead without driver text.
func stringSet(ctx context.Context, tx pgx.Tx, what, query string) (map[string]bool, error) {
	rows, err := statementOf(query).query(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("read staged %s: %w", what, backup.ErrExportRead)
	}

	defer rows.Close()

	out := map[string]bool{}

	for rows.Next() {
		var value string

		if scanErr := rows.Scan(&value); scanErr != nil {
			return nil, fmt.Errorf("read staged %s: %w", what, backup.ErrExportRead)
		}

		out[value] = true
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read staged %s: %w", what, backup.ErrExportRead)
	}

	return out, nil
}

// checkKeptGrants reports ErrRestoreAccessMismatch when a current kept grant
// names a namespace or a unit the staged backup does not hold.
func checkKeptGrants(
	ctx context.Context, tx pgx.Tx, live string, stagedNS, stagedUnits map[string]bool,
) error {
	rows, err := statementOf("SELECT "+pgIdent("id")+", "+pgIdent("namespace")+", "+pgIdent("target")+
		" FROM "+pgIdent(live)+".grants WHERE revoked_at_ms IS NULL").query(ctx, tx)
	if err != nil {
		return fmt.Errorf("check kept grants: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var id, ns, target string

		if scanErr := rows.Scan(&id, &ns, &target); scanErr != nil {
			return fmt.Errorf("check kept grants: %w", backup.ErrExportRead)
		}

		if ns != "" && !stagedNS[ns] {
			return fmt.Errorf(
				"kept grant %q names missing namespace %q: %w",
				id,
				ns,
				backup.ErrRestoreAccessMismatch,
			)
		}

		if unitID, ok := strings.CutPrefix(target, "unit:"); ok && !stagedUnits[unitID] {
			return fmt.Errorf(
				"kept grant %q names missing unit %q: %w",
				id,
				target,
				backup.ErrRestoreAccessMismatch,
			)
		}
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("check kept grants: %w", backup.ErrExportRead)
	}

	return nil
}

// checkKeptPrincipals reports ErrRestoreAccessMismatch when a current kept
// namespace-scoped principal names a namespace ID the staged backup does not
// hold. The check reads the ID, not the name: a staged namespace of the same
// name with another ID is another namespace.
func checkKeptPrincipals(
	ctx context.Context, tx pgx.Tx, live string, stagedNSIDs map[string]bool,
) error {
	rows, err := statementOf("SELECT "+pgIdent("id")+", "+pgIdent("namespace_id")+
		" FROM "+pgIdent(live)+".principals WHERE deleted_at_ms IS NULL").query(ctx, tx)
	if err != nil {
		return fmt.Errorf("check kept principals: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			id string
			// A principal of the installation has a NULL namespace ID.
			nsID *string
		)

		if scanErr := rows.Scan(&id, &nsID); scanErr != nil {
			return fmt.Errorf("check kept principals: %w", backup.ErrExportRead)
		}

		if nsID == nil {
			continue
		}

		if !stagedNSIDs[*nsID] {
			return fmt.Errorf(
				"kept principal %q names missing namespace ID %q: %w",
				id,
				*nsID,
				backup.ErrRestoreAccessMismatch,
			)
		}
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("check kept principals: %w", backup.ErrExportRead)
	}

	return nil
}

// mergePrincipals updates the staged principals the live schema also holds,
// deletes the staged ones the live schema does not hold, and then inserts
// the live ones the staging schema misses. The children are already gone,
// so every delete keeps the foreign keys. Update and delete run before the
// insert, so a principal deleted and created again with the same subject
// does not hit the subject unique index.
func mergePrincipals(ctx context.Context, tx pgx.Tx, live, staging string) error {
	columns, err := tableColumns(ctx, tx, live, backup.TablePrincipals)
	if err != nil {
		return err
	}

	if err := updateExistingPrincipals(ctx, tx, live, staging, columns); err != nil {
		return err
	}

	deleteQuery := "DELETE FROM " + pgIdent(staging) + "." + pgIdent(backup.TablePrincipals) +
		" WHERE id NOT IN (SELECT id FROM " + pgIdent(live) + "." + pgIdent(backup.TablePrincipals) + ")"
	if _, err := statementOf(deleteQuery).exec(ctx, tx); err != nil {
		return keepAccessError("clear extra staged principals", err)
	}

	quoted := make([]string, 0, len(columns))
	for _, column := range columns {
		quoted = append(quoted, pgIdent(column))
	}

	insertQuery := "INSERT INTO " + pgIdent(staging) + "." + pgIdent(backup.TablePrincipals) +
		" (" + strings.Join(quoted, ", ") + ")" +
		" SELECT " + strings.Join(qualifiedColumns("src", columns), ", ") +
		" FROM " + pgIdent(live) + "." + pgIdent(backup.TablePrincipals) + " AS src" +
		" WHERE id NOT IN (SELECT id FROM " + pgIdent(staging) + "." + pgIdent(backup.TablePrincipals) + ")"
	if _, err := statementOf(insertQuery).exec(ctx, tx); err != nil {
		return keepAccessError("keep staged principals", err)
	}

	return nil
}

// updateExistingPrincipals writes the live values over the staged principals
// with the same ID.
func updateExistingPrincipals(
	ctx context.Context, tx pgx.Tx, live, staging string, columns []string,
) error {
	sets := make([]string, 0, len(columns))

	for _, column := range columns {
		if column == "id" {
			continue
		}

		sets = append(sets, pgIdent(column)+" = "+pgIdent("live")+"."+pgIdent(column))
	}

	if len(sets) == 0 {
		return nil
	}

	updateQuery := "UPDATE " + pgIdent(staging) + "." + pgIdent(backup.TablePrincipals) +
		" AS staged SET " + strings.Join(sets, ", ") +
		" FROM " + pgIdent(live) + "." + pgIdent(backup.TablePrincipals) + " AS live WHERE staged.id = live.id"
	if _, err := statementOf(updateQuery).exec(ctx, tx); err != nil {
		return keepAccessError("keep staged principals", err)
	}

	return nil
}

// tableColumns returns the column names of table in schema in ordinal order.
func tableColumns(ctx context.Context, tx pgx.Tx, schema, table string) ([]string, error) {
	rows, err := statementOf(`SELECT column_name FROM information_schema.columns`+
		` WHERE table_schema = $1 AND table_name = $2 ORDER BY ordinal_position`).query(ctx, tx, schema, table)
	if err != nil {
		return nil, fmt.Errorf("read columns of table %q: %w", table, backup.ErrExportRead)
	}

	defer rows.Close()

	var out []string

	for rows.Next() {
		var name string

		if scanErr := rows.Scan(&name); scanErr != nil {
			return nil, fmt.Errorf("read columns of table %q: %w", table, backup.ErrExportRead)
		}

		out = append(out, name)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read columns of table %q: %w", table, backup.ErrExportRead)
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("read columns of table %q: %w", table, backup.ErrExportRead)
	}

	return out, nil
}

// qualifiedColumns answers alias.column for every column.
func qualifiedColumns(alias string, columns []string) []string {
	out := make([]string, 0, len(columns))

	for _, column := range columns {
		out = append(out, pgIdent(alias)+"."+pgIdent(column))
	}

	return out
}

// keepAccessError maps a foreign key failure while keeping the access tables
// to ErrRestoreAccessMismatch, so the restore reports the mismatch instead
// of driver text. Any other failure keeps its cause.
func keepAccessError(op string, err error) error {
	if err == nil {
		return nil
	}

	if isForeignKeyError(err) {
		return fmt.Errorf("%s: %w", op, backup.ErrRestoreAccessMismatch)
	}

	return fmt.Errorf("%s: %w", op, err)
}

// isForeignKeyError reports whether err is a foreign key violation.
func isForeignKeyError(err error) bool {
	if err == nil {
		return false
	}

	return strings.Contains(err.Error(), "violates foreign key") ||
		strings.Contains(err.Error(), "foreign key constraint")
}
