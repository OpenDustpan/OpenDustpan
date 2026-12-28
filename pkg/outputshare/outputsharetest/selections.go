package outputsharetest

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// Names of the cases of the outputs that a rule shares.
const (
	plainOutput  = "vpc_id"
	secretOutput = "db_password"
	// heldRule is the rule of RuleWithOutput.
	heldRule = "rule-1"
)

// ruleSelectionCases are the cases of the outputs that a rule shares.
func ruleSelectionCases() []suiteCase {
	return []suiteCase{
		{testSelectionRoundTrip, "store: get, list and find return the outputs that a rule names"},
		{testSelectionRefusesNothing, "store: put refuses a rule that shares no output"},
		{testSelectionReplace, "store: replace sets the outputs, adds 1 to the version and writes the entry"},
		{testSelectionReplaceKeyed, "store: replace with a completion stores the answer with the new rule"},
		{testSelectionReplaceKeyLost, "store: replace with a lost record answers ErrLost and changes nothing"},
		{testSelectionReplaceOldVersion, "store: replace at another version answers ErrConflict and changes nothing"},
		{
			testSelectionReplaceHidden,
			"store: replace of an unknown rule and of a rule of another producer answers ErrNotFound",
		},
		{testSelectionReplaceInvalid, "store: replace refuses an invalid selection, version, ID, producer and entry"},
		{testSelectionReplaceFence, "store: replace refuses a stale fence and a fence of another namespace"},
		{testSelectionOtherNamespace, "store: rules of two namespaces with one ID keep their own outputs and version"},
		{testSelectionDeleteOldVersion, "store: delete at another version answers ErrConflict and keeps the rule"},
		{testSelectionDelete, "store: a rule with the ID of a deleted rule does not get its outputs"},
		{testSelectionPurge, "store: the purge of a unit removes a rule that names outputs"},
		{testSelectionDamaged, "store: a rule with a stored output that is not valid matches nothing"},
	}
}

// mustNamed returns the selection of the named outputs.
func mustNamed(t *testing.T, plain, secret []string) outputshare.Selection {
	t.Helper()

	s, err := outputshare.OnlyNamed(plain, secret)
	if err != nil {
		t.Fatalf("OnlyNamed(%q, %q): %v", plain, secret, err)
	}

	return s
}

// mustEachPlain returns the selection of each plain output and of the secret
// outputs with the names.
func mustEachPlain(t *testing.T, secret ...string) outputshare.Selection {
	t.Helper()

	s, err := outputshare.EachPlain(secret)
	if err != nil {
		t.Fatalf("EachPlain(%q): %v", secret, err)
	}

	return s
}

// wantShares fails the test unless Get gives the rule at the version with the
// selection.
func (r *ruleRig) wantShares(producer identity.Object, id outputshare.ID, version int64, s outputshare.Selection) {
	r.t.Helper()

	got, err := r.h.Store.Get(r.t.Context(), producer, id)
	if err != nil {
		r.t.Fatalf("Get(%s): %v", id, err)
	}

	if got.Version != version || !reflect.DeepEqual(got.Shares, s) {
		r.t.Fatalf("Get(%s) = version %d with %+v, want version %d with %+v", id, got.Version, got.Shares, version, s)
	}
}

// replace changes the outputs of the rule with the current fence.
func (r *ruleRig) replace(
	producer identity.Object, id outputshare.ID, version int64, s outputshare.Selection,
) (outputshare.Rule, error) {
	r.t.Helper()

	fence := r.fence()

	c := outputshare.Change{Producer: producer, ID: id, Version: version, Shares: s}

	return r.h.Store.Replace(r.t.Context(), c, fence, replaceEntry(fence, producer, id))
}

// replaceEntry returns the audit entry of a change of the rule id.
func replaceEntry(fence namespace.Fence, producer identity.Object, id outputshare.ID) audit.Entry {
	rule := emptyRule()
	rule.ID = id
	rule.Producer = producer

	return ruleEntry(fence, *rule)
}

func testSelectionRoundTrip(t *testing.T, h Harness) {
	t.Helper()

	r := newRuleRig(t, h)
	a := r.unit("a", "")

	for i, s := range []outputshare.Selection{
		outputshare.AllPlain(),
		mustEachPlain(t, secretOutput),
		mustNamed(t, []string{plainOutput, "a,b", "é", "it's \"x\""}, []string{secretOutput, "p"}),
		mustNamed(t, nil, []string{"token"}),
		mustNamed(t, []string{strings.Repeat("n", outputshare.MaxOutputNameBytes)}, nil),
	} {
		b := r.unit("b"+string(rune('0'+i)), "")
		rule := r.rule(a.Unit, b.Unit)
		rule.Shares = s
		r.mustPut(rule)
		r.wantShares(a.Unit, rule.ID, 1, s)

		found, err := r.find(a, b)
		if err != nil || len(found) != 1 || !reflect.DeepEqual(found[0].Shares, s) || found[0].Version != 1 {
			t.Fatalf("Find = %+v, %v, want the selection %+v", found, err, s)
		}

		rules := r.list(a.Unit)
		if last := rules[len(rules)-1]; last.ID != rule.ID || !reflect.DeepEqual(last.Shares, s) {
			t.Fatalf("List ends with %+v, want the selection %+v", last, s)
		}
	}
}

func testSelectionRefusesNothing(t *testing.T, h Harness) {
	t.Helper()

	r := newRuleRig(t, h)
	a, b := r.unit("a", ""), r.unit("b", "")
	rule := r.rule(a.Unit, b.Unit)
	rule.Shares = outputshare.Selection{}

	r.wantPutErr(rule, outputshare.ErrInvalid)
}

func testSelectionReplace(t *testing.T, h Harness) {
	t.Helper()

	r := newRuleRig(t, h)
	a, b, c := r.unit("a", ""), r.unit("b", ""), r.unit("c", "")
	rule, sibling := r.link(a.Unit, b.Unit), r.rule(a.Unit, c.Unit)
	sibling.Shares = mustNamed(t, []string{"zone"}, nil)
	r.mustPut(sibling)

	before := r.auditCount()

	for i, s := range []outputshare.Selection{
		mustNamed(t, []string{plainOutput, "zone"}, []string{secretOutput}),
		// The name moves from one list to the other one.
		mustNamed(t, []string{secretOutput}, nil),
		outputshare.AllPlain(),
	} {
		version := int64(i) + 1

		got, err := r.replace(a.Unit, rule.ID, version, s)
		if err != nil {
			t.Fatalf("Replace at version %d: %v", version, err)
		}

		if got.ID != rule.ID || got.Producer != rule.Producer || got.Consumer != rule.Consumer ||
			got.CreatedBy != rule.CreatedBy || got.Version != version+1 || !reflect.DeepEqual(got.Shares, s) {
			t.Fatalf("Replace = %+v, want version %d with %+v", got, version+1, s)
		}

		r.wantShares(a.Unit, rule.ID, version+1, s)

		if h.Audited != nil && r.auditCount() != before+i+1 {
			t.Fatalf("%d changes wrote %d audit entries", i+1, r.auditCount()-before)
		}
	}

	r.wantShares(a.Unit, sibling.ID, 1, sibling.Shares)
}

// wantReplaceErr fails the test unless the change fails with want, and the rule
// of owner and the audit log stay as they were.
func (r *ruleRig) wantReplaceErr(owner *outputshare.Rule, want error, change func() (outputshare.Rule, error)) {
	r.t.Helper()

	before := r.auditCount()

	if got, err := change(); !errors.Is(err, want) || got.ID != "" {
		r.t.Fatalf("Replace = %+v, %v, want %v and no rule", got, err, want)
	}

	r.wantShares(owner.Producer, owner.ID, 1, owner.Shares)

	if got := r.auditCount(); got != before {
		r.t.Fatalf("a refused Replace wrote %d audit entries", got-before)
	}
}

func testSelectionReplaceOldVersion(t *testing.T, h Harness) {
	t.Helper()

	r := newRuleRig(t, h)
	a, b := r.unit("a", ""), r.unit("b", "")
	rule := r.link(a.Unit, b.Unit)
	s := mustNamed(t, []string{plainOutput}, nil)

	r.wantReplaceErr(&rule, outputshare.ErrConflict, func() (outputshare.Rule, error) {
		return r.replace(a.Unit, rule.ID, 1+1, s)
	})

	if _, err := r.replace(a.Unit, rule.ID, 1, s); err != nil {
		t.Fatalf("Replace at the current version: %v", err)
	}

	if _, err := r.replace(a.Unit, rule.ID, 1, outputshare.AllPlain()); !errors.Is(err, outputshare.ErrConflict) {
		t.Fatalf("a second Replace at version 1 = %v, want ErrConflict", err)
	}

	const changed = 2

	r.wantShares(a.Unit, rule.ID, changed, s)
}

func testSelectionReplaceHidden(t *testing.T, h Harness) {
	t.Helper()

	r := newRuleRig(t, h)
	a, b := r.unit("a", "team"), r.unit("b", "")
	rule := r.link(a.Unit, b.Unit)

	producers := []identity.Object{b.Unit, collectionOf(a), nsObject(r.ns)}
	for i := range producers {
		producer := producers[i]
		r.wantReplaceErr(&rule, outputshare.ErrNotFound, func() (outputshare.Rule, error) {
			return r.replace(producer, rule.ID, 1, mustNamed(t, []string{"x"}, nil))
		})
	}

	r.wantReplaceErr(&rule, outputshare.ErrNotFound, func() (outputshare.Rule, error) {
		return r.replace(a.Unit, "rule-unknown", 1, mustNamed(t, []string{"x"}, nil))
	})
}

func testSelectionReplaceInvalid(t *testing.T, h Harness) {
	t.Helper()

	r := newRuleRig(t, h)
	a, b := r.unit("a", ""), r.unit("b", "")
	rule := r.link(a.Unit, b.Unit)
	s := mustNamed(t, []string{"x"}, nil)

	noTime := replaceEntry(r.fence(), a.Unit, rule.ID)
	noTime.At = time.Time{}

	for name, change := range map[string]func() (outputshare.Rule, error){
		"the zero selection": func() (outputshare.Rule, error) {
			return r.replace(a.Unit, rule.ID, 1, outputshare.Selection{})
		},
		"version 0": func() (outputshare.Rule, error) { return r.replace(a.Unit, rule.ID, 0, s) },
		"a bad ID":  func() (outputshare.Rule, error) { return r.replace(a.Unit, "Bad ID", 1, s) },
		"no stable ID": func() (outputshare.Rule, error) {
			return r.replace(a.Unit.WithUnitID(""), rule.ID, 1, s)
		},
		"an entry with no time": func() (outputshare.Rule, error) {
			c := outputshare.Change{Producer: a.Unit, ID: rule.ID, Version: 1, Shares: s}

			return h.Store.Replace(t.Context(), c, r.fence(), noTime)
		},
	} {
		t.Log(name)
		r.wantReplaceErr(&rule, outputshare.ErrInvalid, change)
	}
}

func testSelectionReplaceFence(t *testing.T, h Harness) {
	t.Helper()

	r := newRuleRig(t, h)
	a, b := r.unit("a", ""), r.unit("b", "")
	rule := r.link(a.Unit, b.Unit)
	fence := r.fence()

	for _, bad := range []namespace.Fence{
		{Namespace: acme, FailoverVersion: fence.FailoverVersion - 1},
		{Namespace: acme, FailoverVersion: fence.FailoverVersion + 1},
		h.Namespace(t, globex.String()),
	} {
		r.wantReplaceErr(&rule, namespace.ErrFenced, func() (outputshare.Rule, error) {
			c := outputshare.Change{
				Producer: a.Unit, ID: rule.ID, Version: 1, Shares: mustNamed(t, []string{"x"}, nil),
			}

			return h.Store.Replace(t.Context(), c, bad, replaceEntry(bad, a.Unit, rule.ID))
		})
	}
}

// wantOnlyRule fails the test unless rule is the one rule of its producer, at the
// version and with its own outputs.
func wantOnlyRule(t *testing.T, h Harness, rule *outputshare.Rule, version int64) {
	t.Helper()

	got, err := h.Store.Get(t.Context(), rule.Producer, rule.ID)
	if err != nil || got.Version != version || !reflect.DeepEqual(got.Shares, rule.Shares) {
		t.Fatalf("Get in %s = %+v, %v, want version %d with %+v",
			rule.Producer.Namespace(), got, err, version, rule.Shares)
	}

	list, err := h.Store.List(t.Context(), rule.Producer)
	if err != nil || len(list) != 1 || !reflect.DeepEqual(list[0].Shares, rule.Shares) {
		t.Fatalf("List in %s = %+v, %v, want %+v", rule.Producer.Namespace(), list, err, rule.Shares)
	}
}

// testSelectionOtherNamespace saves one rule ID in two namespaces. The ID is
// unique in one namespace only, so each read and each change must also match
// the namespace.
func testSelectionOtherNamespace(t *testing.T, h Harness) {
	t.Helper()

	fences := []namespace.Fence{h.Namespace(t, acme.String()), h.Namespace(t, globex.String())}
	names := [][]string{{"acme_output"}, {"globex_output", plainOutput}}
	rules := make([]*outputshare.Rule, 0, len(fences))

	for i, fence := range fences {
		rule := namespaceRule(fence, "rule-same", mustNamed(t, names[i], nil))
		if err := h.Store.Put(t.Context(), *rule, fence, ruleEntry(fence, *rule)); err != nil {
			t.Fatalf("Put in %s: %v", fence.Namespace, err)
		}

		rules = append(rules, rule)
	}

	wantOnlyRule(t, h, rules[0], 1)
	wantOnlyRule(t, h, rules[1], 1)

	rules[0].Shares = mustNamed(t, []string{"new_output"}, nil)

	_, err := h.Store.Replace(t.Context(), outputshare.Change{
		Producer: rules[0].Producer, ID: rules[0].ID, Version: 1, Shares: rules[0].Shares,
	}, fences[0], replaceEntry(fences[0], rules[0].Producer, rules[0].ID))
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}

	const changed = 2

	wantOnlyRule(t, h, rules[0], changed)
	wantOnlyRule(t, h, rules[1], 1)

	r := newRuleRig(t, h)
	a, b := r.unit("a", ""), r.unit("b", "")

	found, err := r.find(a, b)
	if err != nil || len(found) != 1 || !reflect.DeepEqual(found[0].Shares, rules[0].Shares) {
		t.Fatalf("Find = %+v, %v, want the outputs %+v", found, err, rules[0].Shares)
	}
}

func testSelectionDelete(t *testing.T, h Harness) {
	t.Helper()

	r := newRuleRig(t, h)
	a, b := r.unit("a", ""), r.unit("b", "")
	rule := r.rule(a.Unit, b.Unit)
	rule.Shares = mustNamed(t, []string{plainOutput}, []string{secretOutput})
	r.mustPut(rule)

	if err := r.del(a.Unit, rule.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	rule.Shares = outputshare.AllPlain()
	r.mustPut(rule)
	r.wantShares(a.Unit, rule.ID, 1, rule.Shares)
}

func testSelectionDeleteOldVersion(t *testing.T, h Harness) {
	t.Helper()

	r := newRuleRig(t, h)
	a, b := r.unit("a", ""), r.unit("b", "")
	rule := r.link(a.Unit, b.Unit)
	shares := mustNamed(t, []string{plainOutput}, []string{secretOutput})

	if _, err := r.replace(a.Unit, rule.ID, 1, shares); err != nil {
		t.Fatalf("Replace: %v", err)
	}

	const current = 2

	for version, want := range map[int64]error{
		1: outputshare.ErrConflict, 3: outputshare.ErrConflict, 0: outputshare.ErrInvalid, -1: outputshare.ErrInvalid,
	} {
		if err := r.delAt(a.Unit, rule.ID, version); !errors.Is(err, want) {
			t.Fatalf("Delete at version %d = %v, want %v", version, err, want)
		}

		r.wantShares(a.Unit, rule.ID, current, shares)
	}

	if err := r.delAt(b.Unit, rule.ID, 1); !errors.Is(err, outputshare.ErrNotFound) {
		t.Fatalf("Delete by another producer = %v, want ErrNotFound", err)
	}

	if err := r.delAt(a.Unit, rule.ID, current); err != nil {
		t.Fatalf("Delete at the current version: %v", err)
	}

	r.wantIDs(a.Unit)
}

func testSelectionPurge(t *testing.T, h Harness) {
	t.Helper()
	needHook(t, h, "PurgeUnit")

	r := newRuleRig(t, h)
	a, b := r.unit("a", ""), r.unit("b", "")
	rule := r.rule(a.Unit, b.Unit)
	rule.Shares = mustNamed(t, []string{plainOutput}, nil)
	r.mustPut(rule)
	h.PurgeUnit(t, b)
	r.wantIDs(a.Unit)
}

func testSelectionDamaged(t *testing.T, h Harness) {
	t.Helper()

	if h.StoreRawOutput == nil {
		t.Skip("the adapter has no hook StoreRawOutput")
	}

	r := newRuleRig(t, h)
	a := r.unit("a", "")

	for i, tc := range []struct {
		name   string
		output string
		shares outputshare.Selection
		secret bool
	}{
		{name: "an empty name", output: "", shares: mustNamed(t, []string{"x"}, nil), secret: false},
		{name: "a hidden character", output: "vpc\u200b_id", shares: mustNamed(t, []string{"x"}, nil), secret: true},
		{
			name: "a name that is too long", output: strings.Repeat("n", outputshare.MaxOutputNameBytes+1),
			shares: outputshare.AllPlain(), secret: true,
		},
		{
			name: "a plain name in a rule that shares each plain output", output: "x",
			shares: outputshare.AllPlain(), secret: false,
		},
	} {
		b := r.unit("b"+string(rune('0'+i)), "")
		rule := r.rule(a.Unit, b.Unit)
		rule.Shares = tc.shares
		r.mustPut(rule)
		r.wantFind(a, b, rule.ID)

		h.StoreRawOutput(t, r.ns, rule.ID, tc.output, tc.secret)
		t.Log(tc.name)
		r.wantNoRule(a, b)
		r.wantIDs(a.Unit)

		if _, err := r.replace(a.Unit, rule.ID, 1, outputshare.AllPlain()); !errors.Is(err, outputshare.ErrNotFound) {
			t.Fatalf("Replace of a damaged rule = %v, want ErrNotFound", err)
		}
	}
}

// backupRule returns a rule that names outputs, for a test of a backup and a
// restore.
func backupRule(t *testing.T, fence namespace.Fence) *outputshare.Rule {
	t.Helper()

	return namespaceRule(fence, "rule-backup", mustNamed(t, []string{plainOutput, "é"}, []string{secretOutput}))
}

// PutBackupRule saves a rule that names outputs, before a backup.
func PutBackupRule(t *testing.T, store outputshare.Store, fence namespace.Fence) {
	t.Helper()

	rule := backupRule(t, fence)

	if err := store.Put(t.Context(), *rule, fence, ruleEntry(fence, *rule)); err != nil {
		t.Fatalf("put the rule before the backup: %v", err)
	}
}

// ChangeBackupRule gives the rule of PutBackupRule other outputs, after the
// backup.
func ChangeBackupRule(t *testing.T, store outputshare.Store, fence namespace.Fence) {
	t.Helper()

	rule := backupRule(t, fence)
	c := outputshare.Change{Producer: rule.Producer, ID: rule.ID, Version: 1, Shares: outputshare.AllPlain()}

	if _, err := store.Replace(t.Context(), c, fence, replaceEntry(fence, rule.Producer, rule.ID)); err != nil {
		t.Fatalf("replace the outputs after the backup: %v", err)
	}
}

// CheckBackupRule fails the test unless the rule of PutBackupRule has the
// outputs and the version of the backup.
func CheckBackupRule(t *testing.T, store outputshare.Store, fence namespace.Fence) {
	t.Helper()

	rule := backupRule(t, fence)

	got, err := store.Get(t.Context(), rule.Producer, rule.ID)
	if err != nil || got.Version != 1 || !reflect.DeepEqual(got.Shares, rule.Shares) {
		t.Fatalf("the rule after the restore = %+v, %v, want version 1 with %+v", got, err, rule.Shares)
	}
}

// namespaceRule returns the rule id of the namespace of the fence for each unit
// of that namespace.
func namespaceRule(fence namespace.Fence, id outputshare.ID, s outputshare.Selection) *outputshare.Rule {
	rule := emptyRule()
	rule.ID = id
	rule.CreatedBy = tester
	rule.Producer = nsObject(fence.Namespace)
	rule.Consumer = consumerOf(rule.Producer)
	rule.Shares = s

	return rule
}

// RefuseHostileOutputs proves that the table of the outputs refuses each row that
// no writer could make, and that it accepts a good row. The rule rule-1 of
// RuleWithOutput has the output taken. insert writes one row into the table with
// no store code.
func RefuseHostileOutputs(t *testing.T, insert func(rule, output string) error) {
	t.Helper()

	for _, tc := range []struct {
		name, rule, output string
		ok                 bool
	}{
		{name: "an empty name", rule: heldRule, output: "", ok: false},
		{
			name: "a name that is too long", rule: heldRule,
			output: strings.Repeat("n", outputshare.MaxOutputNameBytes+1), ok: false,
		},
		{
			name: "a name that is too long in bytes", rule: heldRule,
			output: strings.Repeat("é", outputshare.MaxOutputNameBytes/2+1), ok: false,
		},
		{name: "a name that the rule has", rule: heldRule, output: "taken", ok: false},
		{name: "a rule that does not exist", rule: "rule-2", output: plainOutput, ok: false},
		{name: "a good row", rule: heldRule, output: plainOutput, ok: true},
	} {
		if err := insert(tc.rule, tc.output); tc.ok != (err == nil) {
			t.Errorf("insert %s = %v, want accepted %t", tc.name, err, tc.ok)
		}
	}
}

// HostileRuleUpdates are statements that set a value that no writer could make,
// on the rule rule-1 of RuleWithOutput. The constraints of the tables refuse
// each of them.
func HostileRuleUpdates() []string {
	return []string{
		"UPDATE output_sharing_rules SET version = 0",
		"UPDATE output_sharing_rules SET version = NULL",
		"UPDATE output_sharing_rules SET shares_each_plain = 2",
		"UPDATE output_sharing_rules SET shares_each_plain = NULL",
		"UPDATE output_sharing_rule_outputs SET secret = 2",
		"UPDATE output_sharing_rule_outputs SET secret = NULL",
	}
}

// RuleWithOutput saves the rule rule-1, which names the output taken.
func RuleWithOutput(t *testing.T, store outputshare.Store, fence namespace.Fence) {
	t.Helper()

	rule := namespaceRule(fence, heldRule, mustNamed(t, []string{"taken"}, nil))

	if err := store.Put(t.Context(), *rule, fence, ruleEntry(fence, *rule)); err != nil {
		t.Fatalf("put the rule: %v", err)
	}
}
