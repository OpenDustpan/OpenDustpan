package classificationstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrUnchanged ends the transaction of a write that has nothing to change.
// The adapter rolls back, so no entry is stored, and reports success.
var ErrUnchanged = errors.New("nothing to change")

// OwnerRow is a principal that a write names as an owner.
type OwnerRow struct {
	Kind      string
	Namespace string
	Disabled  bool
}

// Tx is one transaction of an adapter. Each read that names one row gives
// found false when no row exists. An empty namespace is the installation.
type Tx interface {
	AccountReads
	AccountWrites
	RuleRows
}

// AccountReads reads the principals of external accounts.
type AccountReads interface {
	External(ctx context.Context, id string) (row ExternalRow, found bool, err error)
	ExternalByKey(ctx context.Context, key principal.ExternalKey) (row ExternalRow, found bool, err error)
	// Unclassified reads the principals that no rule classified.
	Unclassified(ctx context.Context, ns string) ([]ExternalRow, error)
	// PersonRecords gives a number above 0 when the principal id sponsors an
	// agent or holds a password, a passkey or a second factor.
	PersonRecords(ctx context.Context, id string) (int64, error)
	Owner(ctx context.Context, id string) (row OwnerRow, found bool, err error)
}

// AccountWrites changes the principals of external accounts. The number is
// the count of the changed rows.
type AccountWrites interface {
	// InsertPrincipal inserts p, or returns principal.ErrAlreadyExists.
	InsertPrincipal(ctx context.Context, p principal.Principal) error
	// SetAccount gives the principal id its external account, or returns
	// principal.ErrAlreadyExists when another principal has the key.
	SetAccount(ctx context.Context, id string, a principal.ExternalAccount) (int64, error)
	SetName(ctx context.Context, id, username, displayName string, atMs int64) (int64, error)
	SetOwner(ctx context.Context, id, ownerID string, atMs int64) (int64, error)
	// Classify makes the principal id a service principal. It changes no
	// break-glass account and no classified principal.
	Classify(ctx context.Context, id string, c principal.Classification) (int64, error)
	Unclassify(ctx context.Context, id string, atMs int64) (int64, error)
}

// RuleRows reads and changes the rules. The number is the count of the
// changed rows.
type RuleRows interface {
	Rules(ctx context.Context, ns string) ([]RuleRow, error)
	Rule(ctx context.Context, ns, id string) (row RuleRow, found bool, err error)
	CountRules(ctx context.Context, ns string) (int64, error)
	InsertRule(ctx context.Context, row RuleRow) (int64, error)
	UpdateRule(ctx context.Context, row RuleRow, storedRevision int64) (int64, error)
	DeleteRule(ctx context.Context, id string, revision int64) (int64, error)
}

// RuleWrite is one checked create or update of a rule. Only CheckRule makes
// one that a store can use.
type RuleWrite struct {
	rule   principal.ClassificationRule
	digest string
	row    RuleRow
}

// OwnerWrite names the principal, its new owner and the namespace of the
// write.
type OwnerWrite struct {
	PrincipalID string
	OwnerID     string
	Namespace   namespace.Name
}

// CheckScope returns principal.ErrInvalid when the fence of w is not the
// fence of the namespace ns, or, for the installation, not the zero value.
//
// Defense in depth: the transaction compares the entry with the fence and the
// fence with the namespace row. This check stays so that a write of one scope
// never runs under the fence of another one, whatever the entry says.
func CheckScope(w principal.ClassificationWrite, ns namespace.Name) error {
	if w.Fence.Namespace != ns || (ns == "" && w.Fence != namespace.Fence{Namespace: "", FailoverVersion: 0}) {
		return fmt.Errorf("%w: the fence names %q, the write names %q", principal.ErrInvalid, w.Fence.Namespace, ns)
	}

	return nil
}

// CheckRule checks a rule write before the transaction. digest is the digest
// of a preview, or empty.
func CheckRule(
	r principal.ClassificationRule, digest string, w principal.ClassificationWrite,
) (RuleWrite, error) {
	var none RuleWrite

	// Defense in depth: only the constructor makes a rule. This check stays so
	// that the zero value is never stored.
	if err := r.Scope().Validate(); err != nil {
		return none, err
	}

	if err := CheckScope(w, r.Scope().Namespace()); err != nil {
		return none, fmt.Errorf("%w: %w", principal.ErrClassificationInvalid, err)
	}

	row, err := RowOf(r)
	if err != nil {
		return none, err
	}

	return RuleWrite{rule: r, digest: digest, row: row}, nil
}

// ListRules returns the rules of the namespace ns.
func ListRules(ctx context.Context, tx Tx, ns namespace.Name) ([]principal.ClassificationRule, error) {
	rows, err := tx.Rules(ctx, ns.String())
	if err != nil {
		return nil, fmt.Errorf("select the classification rules: %w", err)
	}

	out := make([]principal.ClassificationRule, 0, len(rows))

	for i := range rows {
		r, ruleErr := Rule(rows[i])
		if ruleErr != nil {
			return nil, ruleErr
		}

		out = append(out, r)
	}

	return out, nil
}

// GetRule returns the rule id of the namespace ns.
func GetRule(
	ctx context.Context, tx Tx, ns namespace.Name, id principal.ClassificationRuleID,
) (principal.ClassificationRule, error) {
	row, found, err := tx.Rule(ctx, ns.String(), string(id))
	if err != nil {
		return principal.ClassificationRule{}, fmt.Errorf("select the classification rule: %w", err)
	}

	if !found {
		return principal.ClassificationRule{}, principal.ErrNotFound
	}

	return Rule(row)
}

// Get returns the principal of an external account by its ID.
func Get(ctx context.Context, tx Tx, id string) (principal.ExternalPrincipal, error) {
	row, found, err := tx.External(ctx, id)
	if err == nil && !found {
		err = principal.ErrNotFound
	}

	return externalOf(row, err)
}

// GetByKey returns the principal of the external account key.
func GetByKey(ctx context.Context, tx Tx, key principal.ExternalKey) (principal.ExternalPrincipal, error) {
	row, found, err := tx.ExternalByKey(ctx, key)
	if err == nil && !found {
		err = principal.ErrNotFound
	}

	return externalOf(row, err)
}

// externalOf returns the principal of a read that gave row and err.
func externalOf(row ExternalRow, err error) (principal.ExternalPrincipal, error) {
	if err != nil {
		return principal.ExternalPrincipal{}, fmt.Errorf("select the external principal: %w", err)
	}

	return External(row)
}

// rulesFor returns the rules that apply to an account of the namespace ns:
// the rules of the installation, then the rules of the namespace.
func rulesFor(ctx context.Context, tx Tx, ns namespace.Name) ([]principal.ClassificationRule, error) {
	rules, err := ListRules(ctx, tx, "")
	if err != nil || ns == "" {
		return rules, err
	}

	own, err := ListRules(ctx, tx, ns)
	if err != nil {
		return nil, err
	}

	return append(rules, own...), nil
}

// Create stores p as the principal of the account a.
func Create(
	ctx context.Context, tx Tx, p principal.Principal, a principal.ExternalAccount, e *audit.Entry,
) (principal.ExternalPrincipal, error) {
	var none principal.ExternalPrincipal

	rules, err := rulesFor(ctx, tx, p.Namespace)
	if err != nil {
		return none, err
	}

	changes := []audit.Change{
		added("externalSource", a.Key.Source()), added("externalId", a.Key.ID()), added("externalUsername", a.Username),
	}

	c, matched := principal.ClassifyNew(rules, a, atOf(e), e.Subject)
	if matched {
		p.Kind = principal.KindService
		changes = append(changes, added("classificationRule", string(c.RuleID())))
	}

	changes = append(changes, added("kind", string(p.Kind)))

	if err := tx.InsertPrincipal(ctx, p); err != nil {
		return none, err
	}

	if n, err := tx.SetAccount(ctx, p.ID, a); err != nil || n != 1 {
		return none, changedOne("store the external account", n, err)
	}

	if matched {
		if n, err := tx.Classify(ctx, p.ID, c); err != nil || n != 1 {
			return none, changedOne("classify the new principal", n, err)
		}
	}

	addChanges(e, changes)

	return Get(ctx, tx, p.ID)
}

// Rename stores the new username of an account. It returns ErrUnchanged with
// the stored principal when there is nothing to change.
func Rename(
	ctx context.Context, tx Tx, r principal.ExternalRename, ns namespace.Name, e *audit.Entry,
) (principal.ExternalPrincipal, error) {
	var none principal.ExternalPrincipal

	p, err := GetByKey(ctx, tx, r.Key)
	if err != nil {
		return none, err
	}

	if p.Principal.Namespace != ns {
		return none, principal.ErrNotFound
	}

	displayName := r.DisplayName
	if displayName == "" {
		displayName = p.Principal.DisplayName
	}

	if r.Username == p.Username && displayName == p.Principal.DisplayName {
		return p, ErrUnchanged
	}

	changes := []audit.Change{changed("externalUsername", p.Username, r.Username)}
	if displayName != p.Principal.DisplayName {
		changes = append(changes, changed("displayName", p.Principal.DisplayName, displayName))
	}

	n, err := tx.SetName(ctx, p.Principal.ID, r.Username, displayName, atOf(e).UnixMilli())
	if err != nil || n != 1 {
		return none, changedOne("store the new username", n, err)
	}

	if p.Classification.IsZero() {
		more, classifyErr := classifyRename(ctx, tx, p, r.Username, e)
		if classifyErr != nil {
			return none, classifyErr
		}

		changes = append(changes, more...)
	}

	addChanges(e, changes)

	return Get(ctx, tx, p.Principal.ID)
}

// classifyRename classifies p, which gets the username, when the rename goes
// into a glob. It returns the changes for the entry.
func classifyRename(
	ctx context.Context, tx Tx, p principal.ExternalPrincipal, username string, e *audit.Entry,
) ([]audit.Change, error) {
	rules, err := rulesFor(ctx, tx, p.Principal.Namespace)
	if err != nil {
		return nil, err
	}

	a := p.Account()
	a.Username = username

	c, matched := principal.ClassifyRename(rules, p.Username, a, atOf(e), e.Subject)
	if !matched {
		return nil, nil
	}

	if err := classify(ctx, tx, p, c); err != nil {
		return nil, err
	}

	return []audit.Change{
		added("classificationRule", string(c.RuleID())),
		changed("kind", string(p.Principal.Kind), string(principal.KindService)),
	}, nil
}

// classify gives the stored principal p the classification c.
func classify(ctx context.Context, tx Tx, p principal.ExternalPrincipal, c principal.Classification) error {
	// Defense in depth: the statement of each adapter leaves a break-glass
	// account alone too. This check stays so that the whole write fails with
	// its reason. It does not rely on that statement.
	if p.Principal.BreakGlass {
		return fmt.Errorf("classify principal %q: %w", p.Principal.ID, principal.ErrBreakGlassKind)
	}

	records, err := tx.PersonRecords(ctx, p.Principal.ID)
	if err != nil {
		return fmt.Errorf("count the records of a person: %w", err)
	}

	if records > 0 {
		return fmt.Errorf("classify principal %q: %w", p.Principal.ID, principal.ErrPersonRecords)
	}

	if n, err := tx.Classify(ctx, p.Principal.ID, c); err != nil || n != 1 {
		return changedOne("classify the principal", n, err)
	}

	return nil
}

// SetOwner stores the owner of a principal.
func SetOwner(ctx context.Context, tx Tx, w OwnerWrite, e *audit.Entry) error {
	p, err := Get(ctx, tx, w.PrincipalID)
	if err != nil {
		return err
	}

	if p.Principal.Namespace != w.Namespace {
		return principal.ErrNotFound
	}

	if err := checkOwner(ctx, tx, w.OwnerID); err != nil {
		return err
	}

	if n, err := tx.SetOwner(ctx, w.PrincipalID, w.OwnerID, atOf(e).UnixMilli()); err != nil || n != 1 {
		return changedOne("store the owner", n, err)
	}

	addChanges(e, []audit.Change{changed("owner", p.OwnerID, w.OwnerID)})

	return nil
}

// checkOwner returns ErrOwnerInvalid unless id is empty or names a person of
// the installation that exists and is not disabled.
func checkOwner(ctx context.Context, tx Tx, id string) error {
	if id == "" {
		return nil
	}

	row, found, err := tx.Owner(ctx, id)
	if err != nil {
		return fmt.Errorf("select the owner: %w", err)
	}

	if !found || row.Disabled || row.Namespace != "" || principal.Kind(row.Kind) != principal.KindPerson {
		return principal.ErrOwnerInvalid
	}

	return nil
}

// Unclassify makes the principal id of the installation a person again.
func Unclassify(ctx context.Context, tx Tx, id string, e *audit.Entry) error {
	// Defense in depth: the route needs a reason too. This check stays so that
	// no caller of a store makes a person of a machine without one.
	if strings.TrimSpace(e.Reason) == "" {
		return fmt.Errorf("%w: the removal of a classification needs a reason", principal.ErrClassificationInvalid)
	}

	p, err := Get(ctx, tx, id)
	if err != nil {
		return err
	}

	if p.Principal.Namespace != "" {
		return principal.ErrNotFound
	}

	if p.Classification.IsZero() {
		return principal.ErrNotClassified
	}

	if n, err := tx.Unclassify(ctx, id, atOf(e).UnixMilli()); err != nil || n != 1 {
		return changedOne("remove the classification", n, err)
	}

	addChanges(e, []audit.Change{
		changed("classificationRule", string(p.Classification.RuleID()), ""),
		changed("kind", string(p.Principal.Kind), string(principal.KindPerson)),
	})

	return nil
}

// Preview returns the existing principals that r would classify.
func Preview(ctx context.Context, tx Tx, r principal.ClassificationRule) (principal.ReclassifySet, error) {
	matched, err := matches(ctx, tx, r)
	if err != nil {
		return principal.ReclassifySet{}, err
	}

	return setOf(matched), nil
}

func matches(ctx context.Context, tx Tx, r principal.ClassificationRule) ([]principal.ExternalPrincipal, error) {
	rows, err := tx.Unclassified(ctx, r.Scope().Namespace().String())
	if err != nil {
		return nil, fmt.Errorf("select the external principals: %w", err)
	}

	var out []principal.ExternalPrincipal

	for i := range rows {
		p, rowErr := External(rows[i])
		if rowErr != nil {
			return nil, rowErr
		}

		if r.Matcher().Matches(p.Account()) {
			out = append(out, p)
		}
	}

	return out, nil
}

func setOf(ps []principal.ExternalPrincipal) principal.ReclassifySet {
	ids := make([]string, 0, len(ps))
	for i := range ps {
		ids = append(ids, ps[i].Principal.ID)
	}

	return principal.NewReclassifySet(ids)
}

// CreateRule stores the rule of w.
func CreateRule(ctx context.Context, tx Tx, w RuleWrite, e *audit.Entry) (principal.ReclassifySet, error) {
	var none principal.ReclassifySet

	if ownerErr := checkOwner(ctx, tx, w.row.OwnerID); ownerErr != nil {
		return none, ownerErr
	}

	n, err := tx.InsertRule(ctx, w.row)
	if err != nil {
		return none, fmt.Errorf("insert the classification rule: %w", err)
	}

	if n == 0 {
		return none, principal.ErrAlreadyExists
	}

	count, err := tx.CountRules(ctx, w.row.Namespace)
	if err != nil {
		return none, fmt.Errorf("count the classification rules: %w", err)
	}

	if count > principal.MaxClassificationRules {
		return none, principal.ErrRuleLimit
	}

	return reclassify(ctx, tx, w, e)
}

// UpdateRule stores the rule of w over the stored rule. It keeps the
// creator and the creation time of the stored rule.
func UpdateRule(ctx context.Context, tx Tx, w RuleWrite, e *audit.Entry) (principal.ReclassifySet, error) {
	var none principal.ReclassifySet

	stored, err := GetRule(ctx, tx, w.rule.Scope().Namespace(), w.rule.ID())
	if err != nil {
		return none, err
	}

	if w.row.Revision != stored.Fields().Revision+1 {
		return none, principal.ErrRuleStale
	}

	if ownerErr := checkOwner(ctx, tx, w.row.OwnerID); ownerErr != nil {
		return none, ownerErr
	}

	n, err := tx.UpdateRule(ctx, w.row, stored.Fields().Revision)
	if err != nil {
		return none, fmt.Errorf("update the classification rule: %w", err)
	}

	if n == 0 {
		return none, principal.ErrRuleStale
	}

	return reclassify(ctx, tx, w, e)
}

// DeleteRule removes the rule id of the namespace ns.
func DeleteRule(
	ctx context.Context, tx Tx, ns namespace.Name, id principal.ClassificationRuleID, revision int64,
) error {
	if _, err := GetRule(ctx, tx, ns, id); err != nil {
		return err
	}

	n, err := tx.DeleteRule(ctx, string(id), revision)
	if err != nil {
		return fmt.Errorf("delete the classification rule: %w", err)
	}

	if n == 0 {
		return principal.ErrRuleStale
	}

	return nil
}

// reclassify applies the value of existingPrincipals of w to the current set
// and adds the outcome to the entry.
func reclassify(ctx context.Context, tx Tx, w RuleWrite, e *audit.Entry) (principal.ReclassifySet, error) {
	var none principal.ReclassifySet

	matched, err := matches(ctx, tx, w.rule)
	if err != nil {
		return none, err
	}

	set := setOf(matched)

	classified, err := w.rule.Fields().Existing.Decide(set, w.digest)
	if err != nil {
		return none, err
	}

	ids := classified.IDs()

	for i := range matched {
		p := matched[i]

		if _, in := slices.BinarySearch(ids, p.Principal.ID); !in {
			continue
		}

		c, ok := principal.Classify(w.rule, p.Account(), atOf(e), e.Subject)
		if !ok {
			return none, fmt.Errorf("%w: the rule gives no classification", principal.ErrClassificationInvalid)
		}

		if err := classify(ctx, tx, p, c); err != nil {
			return none, err
		}
	}

	addChanges(e, []audit.Change{
		added("existingPrincipals", string(w.rule.Fields().Existing)),
		added("matchedCount", strconv.Itoa(set.Count())),
		added("classifiedCount", strconv.Itoa(classified.Count())),
		added("classifiedPrincipals", strings.Join(ids, "\n")),
	})

	return set, nil
}

// atOf returns the time of the change as a store keeps it.
func atOf(e *audit.Entry) time.Time { return e.At.UTC().Truncate(time.Millisecond) }

// addChanges adds changes to a copy of the changes of e, so the slice of the
// caller stays as it is.
func addChanges(e *audit.Entry, changes []audit.Change) {
	e.Changes = append(slices.Clone(e.Changes), changes...)
}

func added(key, value string) audit.Change {
	return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
}

func changed(key, old, value string) audit.Change {
	return audit.Change{Key: key, Old: &old, New: value, Layer: "", TakesEffect: ""}
}

// changedOne returns the error of a statement that must change one row.
func changedOne(what string, n int64, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}

	return fmt.Errorf("%w: %s: the statement changed %d rows, not 1", principal.ErrNotFound, what, n)
}
