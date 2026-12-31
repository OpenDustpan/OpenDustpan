package classificationstore

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// pageSize is the number of principals that one read of a preview takes.
const pageSize = 500

// ListRules returns every rule. A row that is not valid goes to Unread.
func ListRules(ctx context.Context, tx RuleRows) (serviceclass.RuleSet, error) {
	rows, err := tx.Rules(ctx)
	if err != nil {
		return serviceclass.RuleSet{}, storeerr.Step("select the service classification rules", err)
	}

	set := serviceclass.RuleSet{Rules: make([]serviceclass.Rule, 0, len(rows)), Unread: nil}

	for i := range rows {
		r, rowErr := ruleOf(rows[i])
		if rowErr != nil {
			set.Unread = append(set.Unread, serviceclass.UnreadRule{
				ID: serviceclass.RuleID(rows[i].ID), Revision: rows[i].Revision,
			})

			continue
		}

		set.Rules = append(set.Rules, r)
	}

	return set, nil
}

// GetRule returns the rule id.
func GetRule(ctx context.Context, tx RuleRows, id serviceclass.RuleID) (serviceclass.Rule, error) {
	row, err := ruleRow(ctx, tx, id)
	if err != nil {
		return serviceclass.Rule{}, err
	}

	return ruleOf(row)
}

func ruleRow(ctx context.Context, tx RuleRows, id serviceclass.RuleID) (RuleRow, error) {
	row, found, err := tx.Rule(ctx, string(id))
	if err != nil {
		return RuleRow{}, storeerr.Step("select the service classification rule", err)
	}

	if !found {
		return RuleRow{}, serviceclass.ErrRuleNotFound
	}

	return row, nil
}

// Preview returns the persons that r matches now.
func Preview(ctx context.Context, tx PrincipalReads, r serviceclass.Rule) (serviceclass.Matches, error) {
	existing, unreadable, err := existingPrincipals(ctx, tx)
	if err != nil {
		return serviceclass.Matches{}, err
	}

	set, err := r.Preview(existing)
	if err != nil {
		return serviceclass.Matches{}, err
	}

	return serviceclass.Matches{Set: set, Unreadable: unreadable}, nil
}

// existingPrincipals reads the external principals in pages, and counts those
// whose values are not valid.
func existingPrincipals(ctx context.Context, tx PrincipalReads) ([]serviceclass.Principal, int, error) {
	var (
		out        []serviceclass.Principal
		unreadable int
		after      string
	)

	for {
		rows, err := tx.Page(ctx, after, pageSize)
		if err != nil {
			return nil, 0, storeerr.Step("select the external principals", err)
		}

		for i := range rows {
			if !rows[i].external() {
				continue
			}

			p, rowErr := principalOf(rows[i])
			if rowErr != nil {
				unreadable++

				continue
			}

			out = append(out, p)
		}

		if len(rows) < pageSize {
			return out, unreadable, nil
		}

		after = rows[len(rows)-1].Record.ID
	}
}

// CreateRule stores the new rule r.
func CreateRule(ctx context.Context, tx Tx, r serviceclass.Rule, e *audit.Entry) (serviceclass.Matches, error) {
	// Defense in depth: only CreateRule of serviceclass makes a new rule. This
	// check stays so that the zero rule, which has the revision 0, and a rule of
	// an update are never stored as a new one.
	if r.Fields().Revision != 1 {
		return serviceclass.Matches{}, fmt.Errorf("%w: a new rule has the revision 1", serviceclass.ErrRuleInvalid)
	}

	matches, err := checkRule(ctx, tx, r)
	if err != nil {
		return serviceclass.Matches{}, err
	}

	n, err := tx.InsertRule(ctx, rowOf(r))
	if err != nil {
		return serviceclass.Matches{}, storeerr.Step("insert the service classification rule", err)
	}

	if n != 1 {
		return serviceclass.Matches{}, serviceclass.ErrRuleExists
	}

	describeRule(e, nil, r, matches)

	return matches, nil
}

// checkRule checks the owner of r and the existing persons that r matches.
func checkRule(ctx context.Context, tx Tx, r serviceclass.Rule) (serviceclass.Matches, error) {
	if err := checkOwner(ctx, tx, r.Fields().OwnerID); err != nil {
		return serviceclass.Matches{}, err
	}

	existing, unreadable, err := existingPrincipals(ctx, tx)
	if err != nil {
		return serviceclass.Matches{}, err
	}

	set, err := r.CheckExisting(existing)
	if err != nil {
		return serviceclass.Matches{}, err
	}

	return serviceclass.Matches{Set: set, Unreadable: unreadable}, nil
}

// RuleUpdate is one update of the rule ID with the revision Revision.
type RuleUpdate struct {
	ID       serviceclass.RuleID
	Write    serviceclass.RuleWrite
	Revision int64
}

// UpdateRule applies u to the stored rule and returns the new one.
func UpdateRule(
	ctx context.Context, tx Tx, u RuleUpdate, e *audit.Entry,
) (serviceclass.Rule, serviceclass.Matches, error) {
	var (
		none    serviceclass.Rule
		nothing serviceclass.Matches
	)

	stored, err := GetRule(ctx, tx, u.ID)
	if err != nil {
		return none, nothing, err
	}

	if stored.Fields().Revision != u.Revision {
		return none, nothing, serviceclass.ErrRuleStale
	}

	next, err := stored.Update(u.Write)
	if err != nil {
		return none, nothing, err
	}

	matches, err := checkRule(ctx, tx, next)
	if err != nil {
		return none, nothing, err
	}

	n, err := tx.UpdateRule(ctx, rowOf(next), u.Revision)
	if err != nil {
		return none, nothing, storeerr.Step("update the service classification rule", err)
	}

	// Defense in depth: the check above compares the revision in the same
	// transaction, and the lock of the rule writes orders the updates. This check
	// stays so that the statement alone never overwrites a newer rule.
	if n != 1 {
		return none, nothing, serviceclass.ErrRuleStale
	}

	old := stored.Fields()
	describeRule(e, &old, next, matches)

	return next, matches, nil
}

// DeleteRule removes the rule id with the revision. It does not read the other
// values of the rule, so it removes a rule that is not valid too.
func DeleteRule(ctx context.Context, tx RuleRows, id serviceclass.RuleID, revision int64, e *audit.Entry) error {
	row, err := ruleRow(ctx, tx, id)
	if err != nil {
		return err
	}

	n, err := tx.DeleteRule(ctx, row.ID, revision)
	if err != nil {
		return storeerr.Step("delete the service classification rule", err)
	}

	if n != 1 {
		return serviceclass.ErrRuleStale
	}

	e.Object = serviceclass.RuleRef(id)

	// The values of a rule that is not valid never reach the audit log.
	glob := ""
	if r, rowErr := ruleOf(row); rowErr == nil {
		glob = r.Glob().String()
	}

	addChanges(e, changed("glob", glob, ""), changed("revision", strconv.FormatInt(row.Revision, 10), ""))

	return nil
}

// describeRule adds the write of the rule r to e. old holds the values before
// an update, and is nil for a create.
func describeRule(e *audit.Entry, old *serviceclass.RuleFields, r serviceclass.Rule, m serviceclass.Matches) {
	f := r.Fields()
	e.Object = serviceclass.RuleRef(f.ID)

	glob, owner := added("glob", f.Glob.String()), added("owner", f.OwnerID)
	if old != nil {
		glob = changed("glob", old.Glob.String(), f.Glob.String())
		owner = changed("owner", old.OwnerID, f.OwnerID)
	}

	ids, complete := idList(m.Set.IDs())
	addChanges(
		e, glob, owner,
		added("existingPrincipals", string(f.Existing)),
		added("matchedPrincipals", ids),
		added("matchedPrincipalsComplete", strconv.FormatBool(complete)),
		added("matchedCount", strconv.Itoa(m.Set.Count())),
		added("matchedDigest", m.Set.Digest()),
		added("unknownUsernames", strconv.Itoa(m.Set.Unknown())),
		added("unreadablePrincipals", strconv.Itoa(m.Unreadable)),
	)
}

// checkOwner returns serviceclass.ErrOwnerInvalid unless id is empty or names an
// enabled person of the installation.
func checkOwner(ctx context.Context, tx PrincipalReads, id string) error {
	if id == "" {
		return nil
	}

	row, found, err := tx.ByID(ctx, id)
	if err != nil {
		return storeerr.Step("select the owner", err)
	}

	if !found || row.Record.Kind != principal.KindPerson || row.Record.Namespace != "" ||
		!row.Record.DisabledAt.IsZero() {
		return serviceclass.ErrOwnerInvalid
	}

	return nil
}

// idList returns ids with one on each line. It returns false when the list does
// not hold every ID, because a change of an entry has a limit.
func idList(ids []string) (string, bool) {
	size := 0

	for i, id := range ids {
		size += len(id) + 1
		if size > audit.MaxChangeValueLen {
			return strings.Join(ids[:i], "\n"), false
		}
	}

	return strings.Join(ids, "\n"), true
}

// addChanges adds changes to a copy of the changes of e, so the slice of the
// caller stays as it is.
func addChanges(e *audit.Entry, changes ...audit.Change) {
	e.Changes = append(slices.Clone(e.Changes), changes...)
}

func added(key, value string) audit.Change {
	return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
}

func changed(key, old, value string) audit.Change {
	return audit.Change{Key: key, Old: &old, New: value, Layer: "", TakesEffect: ""}
}
