package profilecarry

import (
	"context"
	"fmt"
	"strings"
)

// Database runs the SQL text of this package in the transaction of the swap.
// The placeholder of each text is "?". An adapter whose driver uses another
// placeholder replaces it.
type Database interface {
	// Run runs a statement.
	Run(ctx context.Context, text string, args ...any) error
	// Read runs a query and calls row for each row, with the scan of the row.
	Read(ctx context.Context, text string, row func(scan func(dest ...any) error) error, args ...any) error
}

// Schemas are the schemas of the swap, quoted for the dialect. An adapter
// takes them from its own names, never from the backup.
type Schemas struct {
	// Restored holds the rows of the backup, which the swap makes live.
	Restored string
	// Before holds the data before the swap.
	Before string
}

// The columns that the swap decides. It copies each other column as it is.
const (
	numberColumn      = "number"
	replacementColumn = "replacement"
)

// Columns returns the columns of profile_retractions that the swap writes. A
// test of each store compares them with the schema.
func Columns() []string {
	return []string{
		"namespace_id", "profile_id", numberColumn, replacementColumn, "reason", "retracted_by", "retracted_at_ms",
	}
}

// Apply reads the retractions of the data before the swap, decides which ones
// come over and writes them into s.Restored. It returns the plan, so the
// adapter can append one audit entry for each change.
func Apply(ctx context.Context, db Database, s Schemas) (Plan, error) {
	in, err := read(ctx, db, s)
	if err != nil {
		return Plan{}, err
	}

	plan := Decide(in)

	return plan, write(ctx, db, s, plan)
}

// sameProfile compares the namespace and the profile of two rows.
func sameProfile(a, b string) string {
	return a + ".namespace_id = " + b + ".namespace_id AND " + a + ".profile_id = " + b + ".profile_id"
}

// sameRevision compares the namespace, the profile and the number of two rows.
func sameRevision(a, b string) string {
	return sameProfile(a, b) + " AND " + a + ".number = " + b + ".number"
}

// sameDocument compares the documents of two rows. The digest alone is not
// enough: it comes from the backup, and nothing compares it with the document.
func sameDocument(a, b string) string {
	return "(" + a + ".document = " + b + ".document OR " + a + ".document_sha256 = " + b + ".document_sha256)"
}

// read returns the input of the decision.
func read(ctx context.Context, db Database, s Schemas) (Input, error) {
	var in Input

	candidates, err := readCandidates(ctx, db, s)
	if err != nil {
		return Input{}, err
	}

	in.Candidates = candidates

	if len(candidates) == 0 {
		return in, nil
	}

	// Only the profiles with a retraction before the swap can change.
	changed := " WHERE EXISTS (SELECT 1 FROM " + s.Before + ".profile_retractions b WHERE " +
		sameProfile("b", "r") + ")"

	revisions := "SELECT r.namespace_id, r.profile_id, r.number, CASE WHEN t.number IS NULL THEN 0 ELSE 1 END" +
		" FROM " + s.Restored + ".profile_revisions r LEFT JOIN " + s.Restored + ".profile_retractions t ON " +
		sameRevision("t", "r") + changed + " ORDER BY r.namespace_id, r.profile_id, r.number"

	err = db.Read(ctx, revisions, func(scan func(dest ...any) error) error {
		var (
			r         Revision
			retracted int64
		)

		scanErr := scan(&r.NamespaceID, &r.ProfileID, &r.Number, &retracted)
		if scanErr != nil {
			return scanErr
		}

		r.Retracted = retracted != 0
		in.Revisions = append(in.Revisions, r)

		return nil
	})
	if err != nil {
		return Input{}, fmt.Errorf("read the restored profile revisions: %w", err)
	}

	tags := "SELECT r.namespace_id, r.profile_id, r.name, r.number FROM " + s.Restored + ".profile_tags r" + changed +
		" ORDER BY r.namespace_id, r.profile_id, r.name"

	err = db.Read(ctx, tags, func(scan func(dest ...any) error) error {
		var t Tag

		scanErr := scan(&t.NamespaceID, &t.ProfileID, &t.Name, &t.Number)
		if scanErr != nil {
			return scanErr
		}

		in.Tags = append(in.Tags, t)

		return nil
	})
	if err != nil {
		return Input{}, fmt.Errorf("read the restored profile tags: %w", err)
	}

	return in, nil
}

// readCandidates reads each revision that the backup holds with no retraction
// and that a retraction of the data before the swap is about: it has the same
// number, or the same document under another number. An earlier restore can give
// a document another number.
//
// The data before the swap can hold the same document under two numbers, for
// example after a rollback, with only one of them retracted. So a revision that
// has the same number and the same document there follows its own row only.
func readCandidates(ctx context.Context, db Database, s Schemas) ([]Candidate, error) {
	// A namespace row that is missing must not hide a retraction.
	text := "SELECT b.namespace_id, b.profile_id, r.number, b.number, COALESCE(n.name, ''), p.name, p.latest," +
		" COALESCE(b.replacement, 0), CASE WHEN " + sameDocument("r", "v") + " THEN 1 ELSE 0 END" +
		" FROM " + s.Before + ".profile_retractions b" +
		" JOIN " + s.Before + ".profile_revisions v ON " + sameRevision("v", "b") +
		" JOIN " + s.Restored + ".profile_revisions r ON " + sameProfile("r", "b") +
		" AND (r.number = b.number OR (" + sameDocument("r", "v") + " AND NOT EXISTS (SELECT 1 FROM " +
		s.Before + ".profile_revisions l WHERE " + sameRevision("l", "r") + " AND l.document = r.document)))" +
		" JOIN " + s.Restored + ".profiles p ON p.namespace_id = b.namespace_id AND p.id = b.profile_id" +
		" LEFT JOIN " + s.Restored + ".namespaces n ON n.id = b.namespace_id" +
		" LEFT JOIN " + s.Restored + ".profile_retractions t ON " + sameRevision("t", "r") +
		" WHERE t.number IS NULL ORDER BY b.namespace_id, b.profile_id, r.number," +
		" CASE WHEN " + sameDocument("r", "v") + " THEN 0 ELSE 1 END," +
		" CASE WHEN r.number = b.number THEN 0 ELSE 1 END, b.number"

	var out []Candidate

	err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
		var (
			c    Candidate
			same int64
		)

		scanErr := scan(
			&c.NamespaceID,
			&c.ProfileID,
			&c.Number,
			&c.Before,
			&c.Namespace,
			&c.Profile,
			&c.Latest,
			&c.Replacement,
			&same,
		)
		if scanErr != nil {
			return scanErr
		}

		// The best match of a revision comes first: the same document, then the
		// same number.
		if n := len(out); n > 0 && out[n-1].key() == c.key() && out[n-1].Number == c.Number {
			return nil
		}

		c.SameDocument = same != 0
		out = append(out, c)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the retracted profile revisions: %w", err)
	}

	return out, nil
}

// write copies the retractions of plan. It adds rows only, so it opens no
// revision that the backup holds retracted.
func write(ctx context.Context, db Database, s Schemas, plan Plan) error {
	columns := Columns()

	values := make([]string, 0, len(columns))
	for _, column := range columns {
		switch column {
		case numberColumn:
			values = append(values, "CAST(? AS BIGINT)")
		case replacementColumn:
			values = append(values, "NULLIF(CAST(? AS BIGINT), 0)")
		default:
			values = append(values, "b."+column)
		}
	}

	text := "INSERT INTO " + s.Restored + ".profile_retractions (" + strings.Join(columns, ", ") + ") SELECT " +
		strings.Join(values, ", ") + " FROM " + s.Before + ".profile_retractions b" +
		" WHERE b.namespace_id = ? AND b.profile_id = ? AND b.number = ?"

	for _, c := range plan.Copies {
		if err := db.Run(ctx, text, c.Number, c.Replacement, c.NamespaceID, c.ProfileID, c.Before); err != nil {
			return fmt.Errorf("keep revision %d of profile %s retracted: %w", c.Number, c.ProfileID, err)
		}
	}

	return nil
}
