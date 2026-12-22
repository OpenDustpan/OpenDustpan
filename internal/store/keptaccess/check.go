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

	live, err := readEntities(ctx, sides.Live)
	if err != nil {
		return err
	}

	staged, err := readEntities(ctx, sides.Staged)
	if err != nil {
		return err
	}

	c := comparison{live: live, staged: staged, namespaces: map[string]backup.NamespaceMismatchError{}, objects: nil}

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
		var into map[string]bool

		switch column.Ref {
		case NamespaceName:
			into = refs.names
		case NamespaceID:
			into = refs.ids
		case NoRef, KeptRow, GrantObject:
			continue
		default:
			// A column with no known kind is a defect of the list: fail closed.
			return keptRefs{}, fmt.Errorf("check the kept access rows, column %s.%s has no kind: %w",
				column.Table, column.Name, backup.ErrExportRead)
		}

		rows, err := read(ctx, live, Query{
			Table: column.Table, Columns: []string{column.Name}, Unset: endedBy(column.Table),
		})
		if err != nil {
			return keptRefs{}, err
		}

		for _, row := range rows {
			// A row of the installation has no namespace: a NULL ID or an empty
			// name. An empty ID is not valid, so the check of the IDs refuses it.
			if row[0] == nil || (column.Ref == NamespaceName && *row[0] == "") {
				continue
			}

			into[*row[0]] = true
		}
	}

	rows, err := read(ctx, live, Query{
		Table: backup.TableGrants, Columns: []string{columnID, columnNamespace, "object", "target"},
		Unset: endedBy(backup.TableGrants),
	})
	if err != nil {
		return keptRefs{}, err
	}

	for _, row := range rows {
		refs.grants = append(refs.grants, grant{
			id: text(row[0]), namespace: text(row[1]), object: text(row[2]), target: text(row[3]),
		})
	}

	return refs, nil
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

// readEntities reads the entities of one side.
func readEntities(ctx context.Context, side Read) (entities, error) {
	out := entities{
		idOf: map[string]string{}, nameOf: map[string]string{}, units: map[string]string{},
		collections: map[string]string{}, profiles: map[string]string{},
	}

	for _, load := range []struct {
		table, key, value string
		into              map[string]string
	}{
		{table: tableNamespaces, key: columnName, value: columnID, into: out.idOf},
		{table: tableNamespaces, key: columnID, value: columnName, into: out.nameOf},
		{table: tableStacks, key: columnID, value: columnNamespace, into: out.units},
		{table: tableWorkspaces, key: columnID, value: columnNamespace, into: out.units},
		{table: tableCollections, key: columnID, value: columnNamespace, into: out.collections},
		{table: tableProfiles, key: columnID, value: "namespace_id", into: out.profiles},
	} {
		rows, err := read(ctx, side, Query{Table: load.table, Columns: []string{load.key, load.value}, Unset: ""})
		if err != nil {
			return entities{}, err
		}

		for _, row := range rows {
			load.into[text(row[0])] = text(row[1])
		}
	}

	return out, nil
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
// The namespace column, the object and the target each name the namespace.
// The authorizer matches the target, so the check does not rely on the column.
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

	if g.namespace != "" {
		c.checkName(g.namespace)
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

	if g.target != g.object {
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
