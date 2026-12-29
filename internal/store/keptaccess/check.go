package keptaccess

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
)

// The tables that hold the entities that a kept row can name.
const (
	tableNamespaces  = "namespaces"
	tableStacks      = "stacks"
	tableWorkspaces  = "workspaces"
	tableCollections = "collections"
	tableProfiles    = "profiles"

	columnID        = "id"
	columnName      = "name"
	columnNamespace = "namespace"
)

// The prefixes of the target of a grant that holds a stable ID.
const (
	unitPrefix       = "unit:"
	collectionPrefix = "collection:"
)

// Query is one read of some columns of a table. The names are constants of
// this package. An adapter quotes them as identifiers.
type Query struct {
	Table   string
	Columns []string
	// Unset names a column that must be NULL in each row, or is empty.
	Unset string
}

// Read runs q on one side of the restore and returns its rows. A NULL is nil.
type Read func(ctx context.Context, q Query) ([][]*string, error)

// Sides holds the reads of the live data and of the staged backup.
type Sides struct {
	Live   Read
	Staged Read
}

// Check returns a *backup.AccessMismatchError when a current kept row names an
// entity that is not the same one in the staged backup, and nil when all of
// them agree. It changes nothing.
//
// It reads the kept rows before the entities, so a namespace that is made
// together with a grant is never missing. A caller that then swaps the data
// must stop each write to the kept tables from before this call to the end of
// the swap: then no new kept row can name another entity.
//
// Defense in depth: the foreign keys of the staged tables refuse some of the
// same rows, and the route decides who may restore. This check relies on
// neither. The restore runs it two times, before it changes the installation
// and again in the swap; each call reads the data itself.
func Check(ctx context.Context, sides Sides) error {
	kept, err := readKept(ctx, sides.Live)
	if err != nil {
		return err
	}

	rows, err := read(
		ctx,
		sides.Live,
		Query{Table: backup.TablePreviewExemptions, Columns: []string{"namespace_id", "unit_id"}, Unset: ""},
	)
	if err != nil {
		return err
	}
	live, err := readLive(ctx, sides.Live)
	if err != nil {
		return err
	}

	staged, err := readStaged(ctx, sides.Staged)
	if err != nil {
		return err
	}

	c := comparison{live: live, staged: staged, namespaces: map[string]backup.NamespaceMismatchError{}, objects: nil}

	c.checkPreview(rows)
	for name := range kept.names {
		c.checkName(name)
	}

	for id := range kept.ids {
		c.checkID(id)
	}

	for _, g := range kept.grants {
		c.checkGrant(g)
	}

	return c.result()
}

// keptRefs holds the references that the current kept rows make to entities
// outside the kept tables.
type keptRefs struct {
	names  map[string]bool
	ids    map[string]bool
	grants []grant
}

// grant is the part of a kept grant that names its object.
type grant struct {
	id, namespace, object, target string
}

// readKept reads the references of the current kept rows, by the kinds that
// Columns gives.
func readKept(ctx context.Context, live Read) (keptRefs, error) {
	refs := keptRefs{names: map[string]bool{}, ids: map[string]bool{}, grants: nil}

	for _, column := range Columns() {
		into, named, err := refs.namespacesOf(column)
		if err != nil {
			return keptRefs{}, err
		}

		if !named {
			continue
		}

		if err := readNamespaces(ctx, live, column, into); err != nil {
			return keptRefs{}, err
		}
	}

	grants, err := readGrants(ctx, live)
	if err != nil {
		return keptRefs{}, err
	}

	refs.grants = grants

	return refs, nil
}

// namespacesOf returns the set that takes the values of column, and whether
// the column names a namespace. A column with no known kind is a defect of
// the list, so it refuses: fail closed.
func (r keptRefs) namespacesOf(column Column) (map[string]bool, bool, error) {
	switch column.Ref {
	case NamespaceName:
		return r.names, true, nil
	case NamespaceID:
		return r.ids, true, nil
	case NoRef, KeptRow, GrantObject, PreviewTarget:
		return map[string]bool{}, false, nil
	default:
		return nil, false, fmt.Errorf("check the kept access rows, column %s.%s has no kind: %w",
			column.Table, column.Name, backup.ErrExportRead)
	}
}

// readNamespaces adds the values of the current rows of column to into.
func readNamespaces(ctx context.Context, live Read, column Column, into map[string]bool) error {
	rows, err := read(ctx, live, Query{
		Table: column.Table, Columns: []string{column.Name}, Unset: endedBy(column.Table),
	})
	if err != nil {
		return err
	}

	for _, row := range rows {
		// A row of the installation has no namespace: a NULL ID or an empty
		// name. An empty ID is not valid, so the check of the IDs refuses it.
		if row[0] == nil || (column.Ref == NamespaceName && *row[0] == "") {
			continue
		}

		into[*row[0]] = true
	}

	return nil
}

// readGrants reads the objects of the current grants.
func readGrants(ctx context.Context, live Read) ([]grant, error) {
	rows, err := read(ctx, live, Query{
		Table: backup.TableGrants, Columns: []string{columnID, columnNamespace, "object", "target"},
		Unset: endedBy(backup.TableGrants),
	})
	if err != nil {
		return nil, err
	}

	out := make([]grant, 0, len(rows))
	for _, row := range rows {
		out = append(out, grant{
			id: text(row[0]), namespace: text(row[1]), object: text(row[2]), target: text(row[3]),
		})
	}

	return out, nil
}

// entities holds the entities of one side that a kept row can name.
type entities struct {
	idOf   map[string]string
	nameOf map[string]string
	// units, collections and profiles map a stable ID to the namespace of the
	// entity: its name, and for a profile its ID.
	units       map[string]string
	collections map[string]string
	profiles    map[string]string
}

// source is one read of entities: the table, its key and value columns, and
// the map that takes them.
type source struct {
	into              map[string]string
	table, key, value string
}

// readLive reads the entities of the live data. It leaves out the units: the
// check looks for them in the backup only, and there can be very many.
func readLive(ctx context.Context, side Read) (entities, error) {
	out := newEntities()

	return out, readSources(ctx, side, out.shared())
}

// readStaged reads the entities of the staged backup.
func readStaged(ctx context.Context, side Read) (entities, error) {
	out := newEntities()

	return out, readSources(ctx, side, append(
		out.shared(),
		source{table: tableStacks, key: columnID, value: columnNamespace, into: out.units},
		source{table: tableWorkspaces, key: columnID, value: columnNamespace, into: out.units},
	))
}

func newEntities() entities {
	return entities{
		idOf: map[string]string{}, nameOf: map[string]string{}, units: map[string]string{},
		collections: map[string]string{}, profiles: map[string]string{},
	}
}

// shared returns the sources that both sides need.
func (e entities) shared() []source {
	return []source{
		{table: tableNamespaces, key: columnName, value: columnID, into: e.idOf},
		{table: tableNamespaces, key: columnID, value: columnName, into: e.nameOf},
		{table: tableCollections, key: columnID, value: columnNamespace, into: e.collections},
		{table: tableProfiles, key: columnID, value: "namespace_id", into: e.profiles},
	}
}

// readSources reads each source into its map. Two entities with one key are
// damage: the second one could hide the first, so the read refuses them. A
// stack and a workspace share one map, because a grant names both by the ID.
func readSources(ctx context.Context, side Read, sources []source) error {
	for _, src := range sources {
		rows, err := read(ctx, side, Query{Table: src.table, Columns: []string{src.key, src.value}, Unset: ""})
		if err != nil {
			return err
		}

		for _, row := range rows {
			key := text(row[0])
			if _, twice := src.into[key]; twice {
				return fmt.Errorf("check the kept access rows, table %q holds a key two times: %w",
					src.table, backup.ErrCorrupt)
			}

			src.into[key] = text(row[1])
		}
	}

	return nil
}

// read runs q and refuses a row with another number of values.
func read(ctx context.Context, side Read, q Query) ([][]*string, error) {
	rows, err := side(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("check the kept access rows, table %q: %w", q.Table, err)
	}

	for _, row := range rows {
		if len(row) != len(q.Columns) {
			return nil, fmt.Errorf("check the kept access rows, table %q: %w", q.Table, backup.ErrExportRead)
		}
	}

	return rows, nil
}

// text returns the value of v, or "" for a NULL.
func text(v *string) string {
	if v == nil {
		return ""
	}

	return *v
}

// comparison collects the references that do not agree.
type comparison struct {
	live, staged entities
	namespaces   map[string]backup.NamespaceMismatchError
	objects      []string
}

// checkName refuses the namespace name unless both sides hold it with one ID.
func (c *comparison) checkName(name string) {
	live, staged := c.live.idOf[name], c.staged.idOf[name]
	if live != "" && live == staged {
		return
	}

	c.namespaces[name] = backup.NamespaceMismatchError{Name: name, LiveID: live, BackupID: staged}
}

// checkID refuses the namespace ID id unless the backup holds it.
func (c *comparison) checkID(id string) {
	if _, held := c.staged.nameOf[id]; held && id != "" {
		return
	}

	name := c.live.nameOf[id]

	key := name
	if key == "" {
		key = id
	}

	c.namespaces[key] = backup.NamespaceMismatchError{Name: name, LiveID: id, BackupID: c.staged.idOf[name]}
}

// checkGrant refuses the object of g unless it is the same one in the backup.
// The namespace column, the object and the target must name one namespace. The
// column is in Columns, so checkName compares that namespace by its ID.
func (c *comparison) checkGrant(g grant) {
	object, err := identity.ParseObject(g.object)
	if err != nil {
		c.refuse(g, "has an object that the server cannot read")

		return
	}

	if object.Namespace().String() != g.namespace {
		c.refuse(g, "names two namespaces")

		return
	}

	if id, ok := strings.CutPrefix(g.target, unitPrefix); ok {
		if parent, held := c.staged.units[id]; !held || parent != g.namespace {
			c.refuse(g, missingObject(g))
		}

		return
	}

	if id, ok := strings.CutPrefix(g.target, collectionPrefix); ok {
		c.checkByID(g, id, g.namespace, c.live.collections, c.staged.collections)

		return
	}

	// A grant on a unit or a collection matches a stable ID only. A name there
	// could match another entity after the restore.
	if g.target != g.object || object.IsUnit() || object.IsCollection() {
		c.refuse(g, "has a target that is not its object")

		return
	}

	if id := object.ProfileID(); id != "" {
		c.checkByID(g, id, c.live.idOf[g.namespace], c.live.profiles, c.staged.profiles)
	}
}

// checkByID refuses the object id of g when only the live data holds it, or
// when it has another parent in the backup. An object that neither side holds
// is deleted, and its ID never comes back, so the grant gives nothing.
func (c *comparison) checkByID(g grant, id, parent string, live, staged map[string]string) {
	got, held := staged[id]
	if _, now := live[id]; !held && !now {
		return
	}

	if !held || got != parent {
		c.refuse(g, missingObject(g))
	}
}

// refuse records that the object of g does not agree, for the reason why.
func (c *comparison) refuse(g grant, why string) {
	c.objects = append(c.objects, fmt.Sprintf("grant %.128q %s", g.id, why))
}

// missingObject says that the backup does not hold the object of g. It quotes
// and shortens the target, so that no value writes a line into a log.
func missingObject(g grant) string {
	return fmt.Sprintf("names %.128q, which the backup does not hold in that namespace", g.target)
}

// result returns the mismatches in order, or nil when there is none.
func (c *comparison) result() error {
	if len(c.namespaces) == 0 && len(c.objects) == 0 {
		return nil
	}

	names := make([]string, 0, len(c.namespaces))
	for name := range c.namespaces {
		names = append(names, name)
	}

	slices.Sort(names)

	list := make([]backup.NamespaceMismatchError, 0, len(names))
	for _, name := range names {
		list = append(list, c.namespaces[name])
	}

	slices.Sort(c.objects)

	return &backup.AccessMismatchError{Namespaces: list, Objects: c.objects}
}

func (c *comparison) checkPreview(rows [][]*string) {
	for _, row := range rows {
		id, unit := text(row[0]), text(row[1])
		name := c.staged.nameOf[id]
		if id == "" || unit == "" || name == "" || c.staged.units[unit] != name {
			c.objects = append(c.objects, "preview exemption has no matching unit in its namespace")
		}
	}
}
