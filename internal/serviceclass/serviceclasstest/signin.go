package serviceclasstest

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/principal"
)

// RunClassification runs the cases of serviceclass.PrincipalStore.
func RunClassification(t *testing.T, newHarness Factory) {
	t.Helper()

	runCases(t, newHarness, slices.Concat(firstSignInCases(), laterSignInCases(), personCases()))
}

func firstSignInCases() []suiteCase {
	return []suiteCase{
		{name: "a new account is a person", run: firstPerson},
		{name: "a new account that a rule matches is a service principal", run: firstClassified},
		{name: "a new account that the store refuses", run: firstRefused},
		{name: "a new account while a rule is not valid", run: firstUnread},
		{name: "a new account and a decision with no fitting outcome", run: firstOutcome},
		{name: "a rule write and a first sign-in never miss each other", run: firstRace},
	}
}

func firstPerson(t *testing.T, h Harness) {
	t.Helper()
	addRule(t, h, svcGlob)

	p := person(personID, personSubject)

	r, err := h.Store.CreateOnSignIn(t.Context(), p, attempt(alice), serviceclass.DecideSignIn, entry())
	if err != nil || r.Decision.Outcome() != serviceclass.OutcomePerson {
		t.Fatalf("first sign-in = %+v, %v; want a person", r, err)
	}

	f := getExternal(t, h, personID)
	if f != r.Principal.Fields() || f.Record != p || f.Username != alice || !f.Classification.IsZero() {
		t.Errorf("stored principal = %+v, want the person with the username", f)
	}

	wantChanges(
		t, lastEntry(t, h, principal.Ref(personID)),
		change{key: keyKind, old: "", value: changePerson}, change{key: keyUsername, old: "", value: alice},
	)
}

func firstClassified(t *testing.T, h Harness) {
	t.Helper()

	rule := addRule(t, h, svcGlob)

	// The rule with the earlier creation time wins.
	late := newRule(t, ruleWrite(t, "svc-a*", "", serviceclass.ExistingSkip, 1))
	if _, err := h.Store.CreateClassificationRule(t.Context(), late, entry()); err != nil {
		t.Fatalf("create the second rule: %v", err)
	}

	r, err := h.Store.CreateOnSignIn(
		t.Context(), person(personID, personSubject), attempt("svc-app"), serviceclass.DecideSignIn, entry(),
	)
	if err != nil || r.Decision.Outcome() != serviceclass.OutcomeClassified {
		t.Fatalf("first sign-in = %+v, %v; want a classified account", r, err)
	}

	f := getExternal(t, h, personID)
	if f != r.Principal.Fields() || f.Record.Kind != principal.KindService || f.Classification.RuleID() != rule.ID() ||
		!f.Classification.At().Equal(suiteTime()) || f.Classification.By() != "system:sign-in" {
		t.Errorf("stored principal = %+v, want a service principal of the first rule", f)
	}

	wantChanges(
		t, lastEntry(t, h, principal.Ref(personID)),
		change{key: keyKind, old: "", value: changeService},
		change{key: keyRule, old: "", value: string(rule.ID())},
	)
	wantCount(t, h, "grants", `SELECT COUNT(*) FROM grants WHERE subject_id = '`+personID+`'`, 0)
}

func firstRefused(t *testing.T, h Harness) {
	t.Helper()
	addPrincipal(t, h, person("prn-taken", "corp:taken"))

	service := person(personID, personSubject)
	service.Kind = principal.KindService

	glass := person(personID, personSubject)
	glass.BreakGlass = true

	inNamespace := person(personID, personSubject)
	inNamespace.Namespace = "acme"

	builtin := person(personID, personSubject)
	builtin.Source = principal.SourceBuiltin

	failing := func(serviceclass.Attempt, serviceclass.RuleSet, serviceclass.Principal) (serviceclass.Decision, error) {
		return serviceclass.Decision{}, errDecide
	}
	skipCheck := func(_ serviceclass.Attempt, _ serviceclass.RuleSet, p serviceclass.Principal) (
		serviceclass.Decision, error,
	) {
		return serviceclass.ClassifyNew(nil, p.Fields().Record, attempt(""))
	}
	before := entries(t, h)

	for _, tc := range []struct {
		want error
		name string
		p    *principal.Principal
	}{
		{name: "a taken subject", p: new(person(personID, "corp:taken")), want: principal.ErrAlreadyExists},
		{name: "a taken ID", p: new(person("prn-taken", personSubject)), want: principal.ErrAlreadyExists},
		{name: "a service principal", p: &service, want: serviceclass.ErrPrincipalInvalid},
		{name: "a break-glass account", p: &glass, want: serviceclass.ErrPrincipalInvalid},
		{name: "a principal of a namespace", p: &inNamespace, want: serviceclass.ErrPrincipalInvalid},
		{name: "a principal of the server", p: &builtin, want: serviceclass.ErrPrincipalInvalid},
		{name: "a local subject", p: new(person(personID, "local:zoe")), want: serviceclass.ErrPrincipalInvalid},
		{name: "a dev subject", p: new(person(personID, "dev:zoe")), want: serviceclass.ErrPrincipalInvalid},
		{name: "a subject with no provider", p: new(person(personID, "zoe")), want: serviceclass.ErrPrincipalInvalid},
	} {
		_, err := h.Store.CreateOnSignIn(t.Context(), *tc.p, attempt(alice), serviceclass.DecideSignIn, entry())
		wantError(t, tc.name, err, tc.want)
	}

	p := person(personID, personSubject)

	_, err := h.Store.CreateOnSignIn(t.Context(), p, attempt(alice), failing, entry())
	wantError(t, "an error of the decision", err, errDecide)

	_, err = h.Store.CreateOnSignIn(t.Context(), p, attempt("a\u202eb"), skipCheck, entry())
	wantError(t, "a hostile username that the decision takes", err, serviceclass.ErrPrincipalInvalid)

	_, err = h.Store.CreateOnSignIn(t.Context(), p, attempt(alice), nil, entry())
	wantError(t, "a sign-in with no decision", err, serviceclass.ErrFunctionMissing)

	wantNoEntry(t, h, before)
	wantCount(t, h, "stored accounts", `SELECT COUNT(*) FROM principals WHERE id = '`+personID+`'`, 0)
	wantCount(t, h, "stored values", `SELECT COUNT(*) FROM external_principals`, 0)
}

func firstUnread(t *testing.T, h Harness) {
	t.Helper()
	addRule(t, h, svcGlob)

	_, err := h.Store.CreateOnSignIn(
		t.Context(), person(personID, personSubject), attempt(""), serviceclass.DecideSignIn, entry(),
	)
	wantError(t, "an unknown username while a rule exists", err, serviceclass.ErrUsernameUnknown)

	breakRules(t, h)

	_, err = h.Store.CreateOnSignIn(
		t.Context(), person(personID, personSubject), attempt(alice), serviceclass.DecideSignIn, entry(),
	)
	wantError(t, "a new account", err, serviceclass.ErrRulesUnread)
	wantCount(t, h, "stored accounts", `SELECT COUNT(*) FROM principals WHERE id = '`+personID+`'`, 0)
}

// decisionOf returns a Decide that always gives d.
func decisionOf(d serviceclass.Decision) serviceclass.Decide {
	return func(serviceclass.Attempt, serviceclass.RuleSet, serviceclass.Principal) (serviceclass.Decision, error) {
		return d, nil
	}
}

func firstOutcome(t *testing.T, h Harness) {
	t.Helper()

	service := person(serviceID, "corp:service")
	service.Kind = principal.KindService

	p, err := serviceclass.NewPrincipal(serviceclass.Fields{
		Record: service, Classification: serviceclass.Classification{}, Username: "", OwnerID: "", SignedIn: false,
	})
	if err != nil {
		t.Fatalf("principal: %v", err)
	}

	stays, err := serviceclass.ClassifySignIn(nil, p, attempt("svc"))
	if err != nil {
		t.Fatalf("decision: %v", err)
	}

	for name, d := range map[string]serviceclass.Decision{"no outcome": {}, "the outcome service": stays} {
		_, createErr := h.Store.CreateOnSignIn(
			t.Context(), person(personID, personSubject), attempt(alice), decisionOf(d), entry(),
		)
		if createErr == nil {
			t.Errorf("%s: the store made an account", name)
		}
	}

	addPrincipal(t, h, service)
	addPrincipal(t, h, person(personID, personSubject))

	isPerson, err := serviceclass.ClassifyNew(nil, person(personID, personSubject), attempt(alice))
	if err != nil {
		t.Fatalf("decision: %v", err)
	}

	for _, tc := range []struct {
		name, subject string
		d             serviceclass.Decision
	}{
		{name: "no outcome", subject: personSubject, d: serviceclass.Decision{}},
		{name: "the outcome service for a person", subject: personSubject, d: stays},
		{name: "the outcome person for a service principal", subject: "corp:service", d: isPerson},
	} {
		for _, username := range []string{"", alice} {
			_, err := h.Store.ClassifyOnSignIn(t.Context(), tc.subject, attempt(username), decisionOf(tc.d), entry())
			if err == nil {
				t.Errorf("%s: the store took the decision for the username %q", tc.name, username)
			}
		}
	}
}

// firstRace runs a rule write and a first sign-in at the same time, with no
// rule before. In each order, one of the two sees the other.
func firstRace(t *testing.T, h Harness) {
	t.Helper()

	for i := range 10 {
		n := strconv.Itoa(i)
		id := "prn-race" + n
		rule := newRule(t, ruleWrite(t, "svc-race"+n, "", serviceclass.ExistingRefuse, 0))

		var (
			wg                sync.WaitGroup
			ruleErr, firstErr error
		)

		wg.Go(func() { _, ruleErr = h.Store.CreateClassificationRule(t.Context(), rule, entry()) })
		wg.Go(func() {
			_, firstErr = h.Store.CreateOnSignIn(
				t.Context(), person(id, "corp:race"+n), attempt("svc-race"+n), serviceclass.DecideSignIn, entry(),
			)
		})
		wg.Wait()

		if firstErr != nil {
			t.Fatalf("first sign-in: %v", firstErr)
		}

		kind := getExternal(t, h, id).Record.Kind

		switch {
		case ruleErr == nil && kind == principal.KindService:
			if err := h.Store.DeleteClassificationRule(t.Context(), rule.ID(), 1, entry()); err != nil {
				t.Fatalf("delete the rule: %v", err)
			}
		case errors.Is(ruleErr, serviceclass.ErrReclassifyRefused) && kind == principal.KindPerson:
		default:
			t.Fatalf("rule write = %v and kind = %q: the two writes missed each other", ruleErr, kind)
		}
	}
}

func laterSignInCases() []suiteCase {
	return []suiteCase{
		{name: "a sign-in that changes nothing writes nothing", run: laterUnchanged},
		{name: "a rename is stored", run: laterRename},
		{name: "a rename into a rule ends the access of the person", run: laterClassified},
		{name: "the last person of an agent with two sponsors", run: laterTwoSponsors},
		{name: "a record that never signed in is a new account", run: laterPreCreated},
		{name: "the first known username that a rule matches", run: laterPassed},
		{name: "a service principal of the API", run: laterService},
		{name: "a rename while a rule is not valid", run: laterUnread},
		{name: "a principal that is not valid stops only its own sign-in", run: laterBadRow},
		{name: "a principal that no rule may change", run: laterRefused},
		{name: "the last site administrator who can sign in", run: laterLastAdministrator},
	}
}

func laterUnchanged(t *testing.T, h Harness) {
	t.Helper()

	want := addAccount(t, h, personID, personSubject, alice).Fields()
	want.SignedIn = true
	before := entries(t, h)

	for _, username := range []string{alice, ""} {
		r := signIn(t, h, personSubject, username)
		if r.Decision.Outcome() != serviceclass.OutcomePerson || r.Principal.Fields() != want {
			t.Errorf("sign-in as %q = %+v, want no change", username, r)
		}
	}

	wantNoEntry(t, h, before)

	_, err := h.Store.ClassifyOnSignIn(t.Context(), personSubject, attempt(alice), nil, entry())
	wantError(t, "a sign-in with no decision", err, serviceclass.ErrFunctionMissing)
}

func laterRename(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, personID, personSubject, alice)
	addAccount(t, h, "prn-other", "corp:other", "bob")

	r := signIn(t, h, personSubject, "alicia")
	if f := getExternal(t, h, personID); f.Username != "alicia" || f != r.Principal.Fields() {
		t.Errorf("stored principal = %+v, want the new username", f)
	}

	wantChanges(
		t, lastEntry(t, h, principal.Ref(personID)), change{key: keyUsername, old: alice, value: "alicia"},
	)

	if f := getExternal(t, h, "prn-other"); f.Username != "bob" {
		t.Errorf("another account = %+v, want its username", f)
	}
}

// The counts of what seedPersonAccess stores for the person, and the number of
// the persons that get it.
const (
	seededPersons  = 2
	seededSessions = 2
	seededPasskeys = 2
	seededMembers  = 2
	seededRunning  = 2
	seededWaiting  = 4
)

// seedPersonAccess gives the person what a classification ends and keeps, and
// gives another person the same.
func seedPersonAccess(t *testing.T, h Harness) {
	t.Helper()

	const other = "prn-other"

	addAccount(t, h, other, "corp:other", "bob")
	addAccount(t, h, "prn-off", "corp:off", "off")
	addAccount(t, h, "prn-gone", "corp:gone", "gone")
	h.ExecForTest(t, `UPDATE principals SET deleted_at_ms = 1 WHERE id = 'prn-gone'`)
	h.ExecForTest(t, `UPDATE principals SET disabled_at_ms = 1 WHERE id = 'prn-off'`)
	h.ExecForTest(t, `INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
		VALUES ('acme', 'local', 1, 1, 'ns-acme')`)

	for _, id := range []string{"live", "ended", "suspended"} {
		h.ExecForTest(t, `INSERT INTO principal_groups (id, name, name_key, created_at_ms, updated_at_ms)
			VALUES ('grp-`+id+`', '`+id+`', '`+id+`', 1, 1)`)
	}

	h.ExecForTest(t, `INSERT INTO group_members
			(group_id, principal_id, added_at_ms, removed_at_ms, state, suspended_at_ms)
		VALUES ('grp-live', 'prn-person', 1, NULL, 'active', 0), ('grp-ended', 'prn-person', 1, 2, 'active', 0),
			('grp-suspended', 'prn-person', 1, NULL, 'suspended', 2), ('grp-live', 'prn-other', 1, NULL, 'active', 0)`)

	for _, id := range []string{personID, other} {
		seedCredentials(t, h, id)
		seedWork(t, h, id)
	}

	addGrant(t, h, personID, access.RoleViewer)
	addGrant(t, h, other, access.RoleViewer)
	addGrant(t, h, personID, access.RoleWriter)
	h.ExecForTest(t, `UPDATE grants SET expires_at_ms = 3 WHERE role = 'writer'`)

	for _, id := range []string{"alone", "shared", "off", "gone"} {
		agent := person("prn-agent-"+id, "corp:agent-"+id)
		agent.Kind = principal.KindService
		addPrincipal(t, h, agent)
		h.ExecForTest(t, `INSERT INTO agent_record (principal_id, creator_id, created_at_ms)
			VALUES ('prn-agent-`+id+`', 'prn-other', 1)`)
		h.ExecForTest(t, `INSERT INTO agent_sponsor (principal_id, sponsor_id, added_by, added_at_ms)
			VALUES ('prn-agent-`+id+`', 'prn-person', 'prn-other', 1)`)
	}

	h.ExecForTest(t, `INSERT INTO agent_sponsor (principal_id, sponsor_id, added_by, added_at_ms)
		VALUES ('prn-agent-shared', 'prn-other', 'prn-other', 1), ('prn-agent-off', 'prn-off', 'prn-other', 1),
			('prn-agent-gone', 'prn-gone', 'prn-other', 1)`)
}

// seedCredentials gives the person id two live sessions and one ended session,
// one live and one revoked token, one passkey that works and one that does not,
// and a one-time code factor.
func seedCredentials(t *testing.T, h Harness, id string) {
	t.Helper()
	h.ExecForTest(t, `INSERT INTO sessions
		(id, principal_id, digest, provider, created_at_ms, last_seen_at_ms, auth_time_ms, ended_at_ms)
		SELECT 'ses-' || p.id || s.n, p.id, 'd-' || p.id || s.n, 'corp', 1, 1, 1, s.ended
		FROM principals p, (SELECT 'a' AS n, 9 AS ended UNION ALL SELECT 'b', NULL UNION ALL SELECT 'c', NULL) s
		WHERE p.id = '`+id+`'`)
	h.ExecForTest(t, `INSERT INTO access_tokens
		(id, principal_id, name, kind, digest, created_at_ms, expires_at_ms, revoked_at_ms)
		SELECT 'tok-' || p.id || s.n, p.id, s.n, 'personal', 'd-' || p.id || s.n, 1, 9000000000000, s.revoked
		FROM principals p, (SELECT 'a' AS n, 9 AS revoked UNION ALL SELECT 'b', NULL) s WHERE p.id = '`+id+`'`)
	addPasskey(t, h, id, "a")
	addPasskey(t, h, id, "off")
	h.ExecForTest(t, `UPDATE passkeys SET suspended_at_ms = 1 WHERE id LIKE '%-off'`)
	seedCodeFactor(t, h, id, "tot-"+id, "(1 = 0), (1 = 0)")
}

func addPasskey(t *testing.T, h Harness, id, name string) {
	t.Helper()

	key := mfa.Passkey{
		CreatedAt: suiteTime(), LastUsedAt: time.Time{}, SuspendedAt: time.Time{}, ID: "pky-" + id + "-" + name,
		PersonID: id, Name: name, CredentialID: []byte("credential-" + id + name), PublicKey: mfatest.ValidPublicKey(),
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}

	if _, err := h.Records.AddPasskey(t.Context(), key, 0, entryFor("passkey:"+key.ID)); err != nil {
		t.Fatalf("add the passkey: %v", err)
	}
}

// seedCodeFactor stores a one-time code factor with the values pending and
// disabled. The sealed bytes are those of a passkey of the person, because the
// two SQL dialects have no common form for bytes.
func seedCodeFactor(t *testing.T, h Harness, id, factorID, state string) {
	t.Helper()
	h.ExecForTest(t, `INSERT INTO mfa_totp_factors (id, person_id, sealed, pending, disabled)
		SELECT '`+factorID+`', '`+id+`', credential_id, `+state+` FROM passkeys WHERE id = 'pky-`+id+`-a'`)
}

// seedWork gives the person id two triggers, of which one uses its rights, and
// one job in each state.
func seedWork(t *testing.T, h Harness, id string) {
	t.Helper()
	h.ExecForTest(t, `INSERT INTO triggers (namespace_id, id, unit_tool, unit_id, kind, preset, cron, source_namespace,
			source_tool, source_unit_id, enabled, last_saver_subject, last_saver_id, run_as_id, paths, created_at_ms, updated_at_ms)
		VALUES ('ns-acme', 'trg-`+id+`', 'pulumi', 'u', 'review-request-push', 'preview', '', '', '', '', 1,
				'x', '`+id+`', '', '', 1, 1),
			('ns-acme', 'trg-as-`+id+`', 'pulumi', 'u', 'review-request-push', 'preview', '', '', '', '', 1,
				'x', '`+id+`', 'prn-robot', '', 1, 1)`)

	for i, state := range []string{
		"running", "canceling", "queued", "awaiting-approval", "dispatched", "awaiting-state", "succeeded",
	} {
		n := strconv.Itoa(i)
		h.ExecForTest(t, `INSERT INTO jobs (id, namespace_id, unit_id, seq, state, wait, current_phase, current_changes,
				current_operation, idempotency_key, version, body, created_at_ms, updated_at_ms)
			SELECT 'job-`+id+n+`', 'ns-acme', 'u-`+id+n+`', COUNT(*) + 1, '`+state+`', '', 0, (1 = 0), '', 'k-`+id+n+`', 1,
				'{"startedByID":"`+id+`"}', 1, 1 FROM jobs`)
	}
}

// liveSessions and liveAccess count the live sessions and the live personal
// tokens of the principal that the caller adds.
const (
	liveSessions = `SELECT COUNT(*) FROM sessions WHERE ended_at_ms IS NULL AND principal_id = `
	liveAccess   = `SELECT COUNT(*) FROM access_tokens WHERE revoked_at_ms IS NULL AND principal_id = `
)

func laterClassified(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, personID, personSubject, alice)
	seedPersonAccess(t, h)

	rule := addRule(t, h, svcGlob)

	r := signIn(t, h, personSubject, "svc-alice")
	if r.Decision.Outcome() != serviceclass.OutcomeClassified {
		t.Fatalf("outcome = %v, want classified", r.Decision.Outcome())
	}

	want := serviceclass.Ended{
		Agents: []string{"prn-agent-alone", "prn-agent-gone", "prn-agent-off"}, Sessions: seededSessions, Tokens: 1,
		Groups: 1, Grants: 1, Triggers: 1, RunningJobs: seededRunning, WaitingJobs: seededWaiting,
	}
	if !reflect.DeepEqual(r.Ended, want) {
		t.Errorf("ended = %+v, want %+v", r.Ended, want)
	}

	f := getExternal(t, h, personID)
	if f != r.Principal.Fields() || f.Record.Kind != principal.KindService || f.Username != "svc-alice" ||
		f.Classification.RuleID() != rule.ID() {
		t.Errorf("stored principal = %+v, want the classified account", f)
	}

	wantChanges(
		t, lastEntry(t, h, principal.Ref(personID)),
		change{key: keyKind, old: changePerson, value: changeService},
		change{key: keyUsername, old: alice, value: "svc-alice"},
		change{key: keyRule, old: "", value: string(rule.ID())},
		change{key: "sessionsEnded", old: "", value: "2"}, change{key: "personalTokensRevoked", old: "", value: "1"},
		change{key: "groups", old: "", value: "1"}, change{key: "grants", old: "", value: "1"},
		change{key: "savedTriggers", old: "", value: "1"}, change{key: "runningJobs", old: "", value: "2"},
		change{key: "waitingJobs", old: "", value: "4"},
		change{key: "agentsWithNoSponsor", old: "", value: "prn-agent-alone\nprn-agent-gone\nprn-agent-off"},
	)

	wantEndedAccess(t, h)
	classifiedStays(t, h, rule.ID())
}

// laterTwoSponsors classifies both sponsors of one agent, one after the other. A
// classified sponsor is no person, so the second classification leaves the agent
// with no active sponsor.
func laterTwoSponsors(t *testing.T, h Harness) {
	t.Helper()

	const agent = "prn-agent-shared"

	addAccount(t, h, personID, personSubject, alice)
	seedPersonAccess(t, h)
	addRule(t, h, svcGlob)

	if r := signIn(t, h, personSubject, "svc-alice"); slices.Contains(r.Ended.Agents, agent) {
		t.Errorf("agents after the first sponsor = %v, want no %s", r.Ended.Agents, agent)
	}

	r := signIn(t, h, "corp:other", "svc-bob")
	if !slices.Equal(r.Ended.Agents, []string{agent}) {
		t.Errorf("agents after the second sponsor = %v, want %s", r.Ended.Agents, agent)
	}

	e := lastEntry(t, h, principal.Ref("prn-other"))
	if !slices.ContainsFunc(e.Changes, func(c audit.Change) bool {
		return c.Key == "agentsWithNoSponsor" && c.New == agent
	}) {
		t.Errorf("changes = %+v, want the agent", e.Changes)
	}
}

// wantEndedAccess checks the rows of the person and of another person after the
// classification.
func wantEndedAccess(t *testing.T, h Harness) {
	t.Helper()

	for _, tc := range []struct {
		name, query string
		want        int64
	}{
		{name: "live sessions", want: 0, query: liveSessions + `'prn-person'`},
		{name: "live tokens", want: 0, query: liveAccess + `'prn-person'`},
		{name: "live sessions of another person", want: seededSessions, query: liveSessions + `'prn-other'`},
		{name: "live tokens of another person", want: 1, query: liveAccess + `'prn-other'`},
		{
			name: "sessions with the first end", want: seededPersons,
			query: `SELECT COUNT(*) FROM sessions WHERE ended_at_ms = 9`,
		},
		{
			name: "one-time code factors", want: 1,
			query: `SELECT COUNT(*) FROM mfa_totp_factors WHERE person_id = 'prn-person'`,
		},
		{
			name: "passkeys", want: seededPasskeys,
			query: `SELECT COUNT(*) FROM passkeys WHERE principal_id = 'prn-person'`,
		},
		{
			name: "members", want: seededMembers,
			query: `SELECT COUNT(*) FROM group_members WHERE principal_id = 'prn-person' AND removed_at_ms IS NULL`,
		},
	} {
		wantCount(t, h, tc.name, tc.query, tc.want)
	}
}

// classifiedStays signs in as the classified person again.
func classifiedStays(t *testing.T, h Harness, rule serviceclass.RuleID) {
	t.Helper()

	// The next sign-in finds a service principal, and changes nothing.
	before := entries(t, h)
	if r := signIn(t, h, personSubject, "svc-alice"); r.Decision.Outcome() != serviceclass.OutcomeService {
		t.Errorf("next outcome = %v, want service", r.Decision.Outcome())
	}

	wantNoEntry(t, h, before)

	// A rename out of the rule changes the username only.
	if r := signIn(t, h, personSubject, alice); r.Decision.Outcome() != serviceclass.OutcomeService {
		t.Errorf("outcome after a rename = %v, want service", r.Decision.Outcome())
	}

	if f := getExternal(t, h, personID); f.Username != alice || f.Classification.RuleID() != rule {
		t.Errorf("principal after a rename = %+v, want its classification", f)
	}
}

func laterPreCreated(t *testing.T, h Harness) {
	t.Helper()
	addPrincipal(t, h, person(personID, personSubject))
	addRule(t, h, svcGlob)

	_, err := h.Store.ClassifyOnSignIn(t.Context(), personSubject, attempt(""), serviceclass.DecideSignIn, entry())
	wantError(t, "a sign-in with no username", err, serviceclass.ErrUsernameUnknown)

	if r := signIn(t, h, personSubject, svcName); r.Decision.Outcome() != serviceclass.OutcomeClassified {
		t.Errorf("outcome = %v, want classified", r.Decision.Outcome())
	}

	wantKind(t, h, personID, principal.KindService)
}

func laterPassed(t *testing.T, h Harness) {
	t.Helper()
	addPrincipal(t, h, person(personID, personSubject))
	markSignedIn(t, h, personID)

	rule := addRule(t, h, svcGlob)

	r := signIn(t, h, personSubject, svcName)
	if r.Decision.Outcome() != serviceclass.OutcomePerson || r.Decision.PassedRule() != rule.ID() {
		t.Errorf("decision = %+v, want a person and the rule that passed", r.Decision)
	}

	wantChanges(
		t, lastEntry(t, h, principal.Ref(personID)),
		change{key: keyUsername, old: "", value: svcName},
		change{key: "matchedRuleNotApplied", old: "", value: string(rule.ID())},
	)
	wantKind(t, h, personID, principal.KindPerson)
}

func laterService(t *testing.T, h Harness) {
	t.Helper()

	service := person(personID, personSubject)
	service.Kind = principal.KindService
	addPrincipal(t, h, service)
	addRule(t, h, svcGlob)

	before := entries(t, h)
	if r := signIn(t, h, personSubject, svcName); r.Decision.Outcome() != serviceclass.OutcomeService {
		t.Errorf("outcome = %v, want service", r.Decision.Outcome())
	}

	wantNoEntry(t, h, before)
	wantCount(t, h, "stored values", `SELECT COUNT(*) FROM external_principals`, 0)
}

func laterUnread(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, personID, personSubject, alice)

	rule := addRule(t, h, botGlob)
	breakRules(t, h)

	for range 2 {
		before := entries(t, h)

		r := signIn(t, h, personSubject, svcName)
		if r.Decision.Outcome() != serviceclass.OutcomePerson || !r.UsernameKept {
			t.Errorf("sign-in = %+v, want a person with the old username", r)
		}

		if f := getExternal(t, h, personID); f.Username != alice {
			t.Errorf("username = %q, want the old one", f.Username)
		}

		if n := entries(t, h); n != before+1 {
			t.Errorf("entries = %d, want one more than %d", n, before)
		}

		wantChanges(t, lastEntry(t, h, principal.Ref(personID)), change{
			key: "usernameKept", old: "", value: "a service classification rule is not readable",
		})
	}

	before := entries(t, h)

	signIn(t, h, personSubject, alice)
	wantNoEntry(t, h, before)

	// The rename is not lost: the first sign-in after the repair sees it.
	if err := h.Store.DeleteClassificationRule(t.Context(), rule.ID(), 1, entry()); err != nil {
		t.Fatalf("delete the rule: %v", err)
	}

	addRule(t, h, svcGlob)

	if r := signIn(t, h, personSubject, svcName); r.Decision.Outcome() != serviceclass.OutcomeClassified {
		t.Errorf("outcome after the repair = %v, want classified", r.Decision.Outcome())
	}
}

func laterBadRow(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, personID, personSubject, alice)
	addAccount(t, h, "prn-other", "corp:other", "bob")
	h.ExecForTest(t, `UPDATE external_principals SET owner_id = 'alice' WHERE principal_id = 'prn-person'`)

	_, err := h.Store.ClassifyOnSignIn(
		t.Context(), personSubject, attempt(alice), serviceclass.DecideSignIn, entry(),
	)
	wantError(t, "sign-in", err, serviceclass.ErrPrincipalUnread)

	_, err = h.Store.GetExternalPrincipal(t.Context(), personID)
	wantError(t, "get", err, serviceclass.ErrPrincipalUnread)

	signIn(t, h, "corp:other", "bobby")
}

func laterRefused(t *testing.T, h Harness) {
	t.Helper()

	for _, id := range []string{"glass", "temp", "deleted", "space"} {
		addAccount(t, h, "prn-"+id, "corp:"+id, "name-"+id)
	}

	addPrincipal(t, h, person("prn-local", "local:zoe"))
	h.ExecForTest(t, `UPDATE principals SET break_glass = (1 = 1) WHERE id = 'prn-glass'`)
	h.ExecForTest(t, `UPDATE principals SET deleted_at_ms = 1 WHERE id = 'prn-deleted'`)
	h.ExecForTest(t, `INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
		VALUES ('acme', 'local', 1, 1, 'ns-acme')`)
	h.ExecForTest(t, `UPDATE principals SET namespace_id = 'ns-acme' WHERE id = 'prn-space'`)
	makeTempAdmin(t, h, "prn-temp", "corp:temp")
	addRule(t, h, svcGlob)

	before := entries(t, h)

	for subject, want := range map[string]error{
		"corp:glass": serviceclass.ErrNotClassifiable, "corp:temp": serviceclass.ErrNotClassifiable,
		"corp:deleted": serviceclass.ErrPrincipalNotFound, "corp:space": serviceclass.ErrPrincipalNotFound,
		"corp:none": serviceclass.ErrPrincipalNotFound, "local:zoe": serviceclass.ErrPrincipalNotFound,
	} {
		_, err := h.Store.ClassifyOnSignIn(t.Context(), subject, attempt(svcName), serviceclass.DecideSignIn, entry())
		wantError(t, "sign-in of "+subject, err, want)
	}

	// The refusal does not wait for a rule that matches.
	_, err := h.Store.ClassifyOnSignIn(t.Context(), "corp:temp", attempt("tim"), serviceclass.DecideSignIn, entry())
	wantError(t, "rename of a temporary administrator", err, serviceclass.ErrNotClassifiable)
	wantNoEntry(t, h, before)

	for _, id := range []string{"prn-glass", "prn-temp", "prn-local"} {
		wantKind(t, h, id, principal.KindPerson)
	}

	wantCount(t, h, "classified principals",
		`SELECT COUNT(*) FROM external_principals WHERE classification_rule_id <> ''`, 0)
}

func laterLastAdministrator(t *testing.T, h Harness) {
	t.Helper()
	h.SetFacts(signinpath.NewFacts([]string{corpID}, nil))
	addAccount(t, h, personID, personSubject, alice)
	addAdministrator(t, h, personID)
	// The provider of the second administrator does not exist, so that person
	// cannot sign in.
	addAccount(t, h, "prn-gone", "gone:admin", "gone")
	addAdministrator(t, h, "prn-gone")

	rule := addRule(t, h, svcGlob)
	before := entries(t, h)

	_, err := h.Store.ClassifyOnSignIn(
		t.Context(), personSubject, attempt(svcName), serviceclass.DecideSignIn, entry(),
	)
	wantError(t, "the last site administrator", err, access.ErrLastSiteAdministrator)

	var refused *serviceclass.ClassifyError
	if !errors.As(err, &refused) || refused.RuleID != rule.ID() || refused.PrincipalID != personID {
		t.Errorf("refusal = %+v, want the rule and the principal", refused)
	}

	wantNoEntry(t, h, before)

	if f := getExternal(t, h, personID); f.Record.Kind != principal.KindPerson || f.Username != alice {
		t.Errorf("principal after the refusal = %+v, want no change", f)
	}

	addAccount(t, h, adminID, "corp:admin", "admin")
	addAdministrator(t, h, adminID)

	if r := signIn(t, h, personSubject, svcName); r.Decision.Outcome() != serviceclass.OutcomeClassified {
		t.Errorf("outcome with another administrator = %v, want classified", r.Decision.Outcome())
	}
}
