package signinsvc_test

import (
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/audit"
)

// ruleHere stands for the ID of the rule of the case.
const ruleHere = "the rule"

// classifyCase is one sign-in of the account with the username. before makes
// the rows after the rule.
type classifyCase struct {
	before   func(t *testing.T, w storeWorld)
	name     string
	username string
	// cause is why the server refuses the account, or empty for a session.
	cause string
	// entry is a change that a success entry of the principal holds. The value
	// ruleHere is the ID of the rule.
	entryKey, entryValue string
	want                 account
	noRule               bool
}

const (
	person       = "person"
	service      = "service"
	keyRule      = "classificationRule"
	keyUsername  = "externalUsername"
	breakRules   = `UPDATE service_classification_rules SET glob = '*'`
	breakAccount = `UPDATE external_principals SET username = 'a' || char(10) || 'b'`
)

// signedInAs makes a person who signed in before, with the stored username.
func signedInAs(username string) func(t *testing.T, w storeWorld) {
	return func(t *testing.T, w storeWorld) {
		t.Helper()
		w.addSignedIn(t, username)
	}
}

// neverSignedIn makes the record of a person who did not sign in yet.
func neverSignedIn(t *testing.T, w storeWorld) {
	t.Helper()
	w.addPerson(t, "")
}

// then runs the statements after before.
func then(before func(t *testing.T, w storeWorld), statements ...string) func(t *testing.T, w storeWorld) {
	return func(t *testing.T, w storeWorld) {
		t.Helper()
		before(t, w)

		for _, s := range statements {
			w.run(t, s)
		}
	}
}

func nothingBefore(t *testing.T, _ storeWorld) { t.Helper() }

func newAccountCases() []classifyCase {
	return []classifyCase{
		{
			name: "a new account that no rule matches", before: nothingBefore, username: "alice", cause: "",
			entryKey: keyUsername, entryValue: "alice", noRule: false,
			want: account{kind: person, username: "alice", rule: ""},
		},
		{
			name: "a new account that a rule matches", before: nothingBefore, username: serviceName,
			cause: signinsvc.CauseClassified, entryKey: keyRule, entryValue: ruleHere, noRule: false,
			want: account{kind: service, username: serviceName, rule: ruleHere},
		},
		{
			name: "a new account with no username", before: nothingBefore, username: "",
			cause: signinsvc.CauseUsername, entryKey: "", entryValue: "", noRule: false,
			want: account{kind: "", username: "", rule: ""},
		},
		{
			name: "a new account with no username and no rule", before: nothingBefore, username: "", cause: "",
			entryKey: "kind", entryValue: person, noRule: true, want: account{kind: person, username: "", rule: ""},
		},
		{
			name: "a new account beside a corrupt rule", before: then(nothingBefore, breakRules), username: "alice",
			cause: signinsvc.CauseRulesUnread, entryKey: "", entryValue: "", noRule: false,
			want: account{kind: "", username: "", rule: ""},
		},
		{
			name: "a record that never signed in and that a rule matches", before: neverSignedIn,
			username: serviceName, cause: signinsvc.CauseClassified, entryKey: keyRule, entryValue: ruleHere,
			noRule: false, want: account{kind: service, username: serviceName, rule: ruleHere},
		},
		{
			name: "a record that never signed in and that no rule matches", before: neverSignedIn,
			username: "alice", cause: "", entryKey: keyUsername, entryValue: "alice", noRule: false,
			want: account{kind: person, username: "alice", rule: ""},
		},
		{
			name: "a record that never signed in with no username", before: neverSignedIn, username: "",
			cause: signinsvc.CauseUsername, entryKey: "", entryValue: "", noRule: false,
			want: account{kind: person, username: "", rule: ""},
		},
		{
			name:   "a record that never signed in beside a corrupt rule",
			before: then(neverSignedIn, breakRules), username: "alice",
			cause: signinsvc.CauseRulesUnread, entryKey: "", entryValue: "", noRule: false,
			want: account{kind: person, username: "", rule: ""},
		},
	}
}

func knownAccountCases() []classifyCase {
	administrator := func(t *testing.T, w storeWorld) {
		t.Helper()
		w.addSignedIn(t, "ops-bot")
		w.addAdministrator(t)
	}

	return []classifyCase{
		{
			name: "a rename in", before: signedInAs("ops-bot"), username: serviceName,
			cause: signinsvc.CauseClassified, entryKey: keyRule, entryValue: ruleHere, noRule: false,
			want: account{kind: service, username: serviceName, rule: ruleHere},
		},
		{
			name: "a rename that no rule matches", before: signedInAs("ops-bot"), username: "alice", cause: "",
			entryKey: keyUsername, entryValue: "alice", noRule: false,
			want: account{kind: person, username: "alice", rule: ""},
		},
		{
			name:   "a rename between two names of one glob",
			before: signedInAs("svc-old"), username: serviceName, cause: "",
			entryKey: keyUsername, entryValue: serviceName, noRule: false,
			want: account{kind: person, username: serviceName, rule: ""},
		},
		{
			name: "the first known username of a person", before: signedInAs(""), username: serviceName,
			cause: "", entryKey: "matchedRuleNotApplied", entryValue: ruleHere, noRule: false,
			want: account{kind: person, username: serviceName, rule: ""},
		},
		{
			name: "a person with no username in the answer", before: signedInAs("ops-bot"), username: "",
			cause: "", entryKey: "", entryValue: "", noRule: false,
			want: account{kind: person, username: "ops-bot", rule: ""},
		},
		{
			name: "a rename in beside a corrupt rule", before: then(signedInAs("ops-bot"), breakRules),
			username: serviceName, cause: "", entryKey: "usernameKept",
			entryValue: "a service classification rule is not readable", noRule: false,
			want: account{kind: person, username: "ops-bot", rule: ""},
		},
		{
			name:   "a person with the same username beside a corrupt rule",
			before: then(signedInAs("ops-bot"), breakRules), username: "ops-bot", cause: "",
			entryKey: "", entryValue: "", noRule: false, want: account{kind: person, username: "ops-bot", rule: ""},
		},
		{
			name: "a corrupt row", before: then(signedInAs("ops-bot"), breakAccount), username: "alice",
			cause: signinsvc.CauseRowUnread, entryKey: "", entryValue: "", noRule: false,
			want: account{kind: person, username: "a\nb", rule: ""},
		},
		{
			name: "the last site administrator", before: administrator,
			username: serviceName, cause: signinsvc.CauseLastAdmin, entryKey: "", entryValue: "", noRule: false,
			want: account{kind: person, username: "ops-bot", rule: ""},
		},
	}
}

// TestSignInClassifies checks what a sign-in through an identity provider makes
// of an account while a rule for svc-* exists: the stored kind and username, the
// session, the entry of the change and the denied entry.
func TestSignInClassifies(t *testing.T) {
	t.Parallel()

	for _, tc := range slices.Concat(newAccountCases(), knownAccountCases()) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.run(t)
		})
	}
}

func (tc *classifyCase) run(t *testing.T) {
	t.Helper()

	w := newStoreWorld(t)

	rule := ""
	if !tc.noRule {
		rule = w.addRule(t)
	}

	tc.before(t, w)

	_, err := w.signIn(t, tc.username)

	want := tc.want
	want.rule = strings.ReplaceAll(want.rule, ruleHere, rule)

	if got := w.account(t); got != want {
		t.Errorf("stored account = %+v, want %+v", got, want)
	}

	checkAccountEntry(t, w, tc.entryKey, strings.ReplaceAll(tc.entryValue, ruleHere, rule))

	switch tc.cause {
	case "":
		if n := w.liveSessions(t); err != nil || n != 1 {
			t.Errorf("sign-in = %v with %d sessions, want one session", err, n)
		}
	case signinsvc.CauseClassified, signinsvc.CauseLastAdmin:
		checkRefusedAccount(t, w, err, tc.cause, rule)
	default:
		checkRefusedAccount(t, w, err, tc.cause, "")
	}
}

// checkAccountEntry fails unless the entry of the change of the principal holds
// the change key with the value. With no key, no such entry may exist.
func checkAccountEntry(t *testing.T, w storeWorld, key, value string) {
	t.Helper()

	var changed []audit.Entry

	entries := w.entries(t)
	for i := range entries {
		e := &entries[i]
		if e.Outcome == audit.OutcomeSuccess && strings.HasPrefix(e.Object, "principal:") &&
			!strings.Contains(e.Object, "#") {
			changed = append(changed, *e)
		}
	}

	if key == "" {
		if len(changed) != 0 {
			t.Errorf("entries of the principal = %+v, want none", changed)
		}

		return
	}

	if len(changed) != 1 || changeOf(&changed[0], key) != value || changed[0].Subject != accountSubject {
		t.Errorf("entries of the principal = %+v, want one of the account with %s = %q", changed, key, value)
	}
}

// checkRefusedAccount fails unless err refuses the account with a neutral
// reason, no session exists, and the denied entry has the cause and the rule.
func checkRefusedAccount(t *testing.T, w storeWorld, err error, cause, rule string) {
	t.Helper()

	r := refusalOf(t, err)
	if r.Reason != signinsvc.ReasonNotTarget || r.Answer != signinsvc.AnswerRefused {
		t.Errorf("refusal = %q %d, want %q refused", r.Reason, r.Answer, signinsvc.ReasonNotTarget)
	}

	if n := w.liveSessions(t); n != 0 {
		t.Errorf("sessions = %d, want none", n)
	}

	entries := w.entries(t)
	if len(entries) == 0 {
		t.Fatal("the refusal has no audit entry")
	}

	last := &entries[len(entries)-1]
	if last.Outcome != audit.OutcomeDenied || reasonOf(last) != signinsvc.ReasonNotTarget ||
		changeOf(last, "cause") != cause || changeOf(last, keyRule) != rule || last.Subject != accountSubject {
		t.Errorf("last entry = %s %+v, want denied with the cause %q and the rule %q",
			last.Outcome, last.Changes, cause, rule)
	}
}

// TestSignInClassifiesLater checks the sign-ins after a classification: a
// service principal gets no session, also after a rename out of the glob, and a
// rename that a corrupt rule hid takes effect after the repair.
func TestSignInClassifiesLater(t *testing.T) {
	t.Parallel()

	t.Run("a service principal and a rename out", func(t *testing.T) {
		t.Parallel()

		w := newStoreWorld(t)
		rule := w.addRule(t)

		for i, username := range []string{serviceName, serviceName, "deploy", ""} {
			_, err := w.signIn(t, username)

			cause := signinsvc.CauseService
			if i == 0 {
				cause = signinsvc.CauseClassified
			}

			checkRefusedAccount(t, w, err, cause, rule)
		}

		if got, want := w.account(t), (account{kind: service, username: "deploy", rule: rule}); got != want {
			t.Errorf("stored account = %+v, want %+v", got, want)
		}
	})

	t.Run("a rename in after the repair of the rules", func(t *testing.T) {
		t.Parallel()

		w := newStoreWorld(t)
		rule := w.addRule(t)
		w.addSignedIn(t, "ops-bot")
		w.run(t, breakRules)

		if _, err := w.signIn(t, serviceName); err != nil {
			t.Fatalf("sign-in beside a corrupt rule = %v, want a session", err)
		}

		w.run(t, `UPDATE service_classification_rules SET glob = 'svc-*'`)

		_, err := w.signIn(t, serviceName)
		checkRefusedAccount(t, w, err, signinsvc.CauseClassified, rule)
	})

	t.Run("a disabled person keeps the stored username", func(t *testing.T) {
		t.Parallel()

		w := newStoreWorld(t)
		w.addRule(t)
		w.addSignedIn(t, "ops-bot")
		w.run(t, `UPDATE principals SET disabled_at_ms = 5`)

		_, err := w.signIn(t, serviceName)
		if r := refusalOf(t, err); r.Reason != signinsvc.ReasonDisabled {
			t.Errorf("refusal = %q, want %q", r.Reason, signinsvc.ReasonDisabled)
		}

		if got, want := w.account(t), (account{kind: person, username: "ops-bot", rule: ""}); got != want {
			t.Errorf("stored account = %+v, want %+v", got, want)
		}
	})
}
