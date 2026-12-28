package classificationstore

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrUnchanged ends the transaction of a sign-in that has nothing to change. The
// adapter rolls back, so no entry is stored, and reports success.
var ErrUnchanged = errors.New("nothing to change")

// errOutcome reports a decision that a store cannot apply to the account.
var errOutcome = errors.New("the decision has no outcome for the account")

// SignIn is one sign-in: the attempt and the decision that the store runs.
type SignIn struct {
	Decide serviceclass.Decide
	Try    serviceclass.Attempt
}

// Validate returns serviceclass.ErrFunctionMissing for a sign-in with no
// decision.
func (s SignIn) Validate() error {
	if s.Decide == nil {
		return fmt.Errorf("%w: a sign-in needs a decision", serviceclass.ErrFunctionMissing)
	}

	return nil
}

// Create stores the new person record with the username of s.
func Create(
	ctx context.Context, tx Tx, record principal.Principal, s SignIn, e *audit.Entry,
) (serviceclass.SignInResult, error) {
	var none serviceclass.SignInResult

	p, err := newPerson(record)
	if err != nil {
		return none, err
	}

	rules, err := ListRules(ctx, tx)
	if err != nil {
		return none, err
	}

	d, err := s.Decide(s.Try, rules, p)
	if err != nil {
		return none, err
	}

	switch d.Outcome() {
	case serviceclass.OutcomePerson:
	case serviceclass.OutcomeClassified:
		// The account is a service principal from its first write, so it is
		// never a person before.
		record.Kind = principal.KindService
	case serviceclass.OutcomeService:
		return none, fmt.Errorf("%w: a new account is no stored service principal", errOutcome)
	default:
		return none, errOutcome
	}

	// Defense in depth: ClassifySignIn checks the username too. This check stays
	// so that a decision that does not check it never stores one.
	after, err := principalAfter(record, d.Classification(), "", s.Try.Username, false)
	if err != nil {
		return none, err
	}

	if err := tx.InsertPrincipal(ctx, record); err != nil {
		if errors.Is(err, principal.ErrAlreadyExists) {
			return none, err
		}

		return none, storeerr.Step("insert the principal", err)
	}

	if err := putValues(ctx, tx, after); err != nil {
		return none, err
	}

	e.Object = principal.Ref(record.ID)
	addChanges(e, added("kind", string(record.Kind)))
	describeDecision(e, "", s.Try.Username, d)

	return serviceclass.SignInResult{
		Principal: after, Decision: d, Ended: nothingEnded(), UsernameKept: false,
	}, nil
}

// newPerson returns the external principal of the new account record.
func newPerson(record principal.Principal) (serviceclass.Principal, error) {
	var none serviceclass.Principal

	// Defense in depth: the principal service makes only a person, and the
	// decision refuses another kind. This check stays so that a caller of the
	// store cannot make a service principal that no rule classified.
	if record.Kind != principal.KindPerson {
		return none, fmt.Errorf("%w: a new account is not a person", serviceclass.ErrPrincipalInvalid)
	}

	p, err := serviceclass.NewPrincipal(serviceclass.Fields{
		Record: record, Classification: serviceclass.Classification{}, Username: "", OwnerID: "", SignedIn: false,
	})
	if err != nil {
		return none, err
	}

	return p, nil
}

// principalAfter returns the principal with the values that a sign-in stores.
func principalAfter(
	record principal.Principal, c serviceclass.Classification, ownerID, username string, signedIn bool,
) (serviceclass.Principal, error) {
	return serviceclass.NewPrincipal(serviceclass.Fields{
		Record: record, Classification: c, Username: username, OwnerID: ownerID, SignedIn: signedIn,
	})
}

// putValues stores the username and the classification of p. A principal with no
// username has no row.
func putValues(ctx context.Context, tx PrincipalWrites, p serviceclass.Principal) error {
	f := p.Fields()
	if f.Username == "" {
		return nil
	}

	if f.Classification.IsZero() {
		n, err := tx.PutUsername(ctx, f.Record.ID, f.Username)

		return oneRow("store the username", n, err)
	}

	n, err := tx.PutClassification(ctx, f.Record.ID, f.Username, f.Classification)

	return oneRow("store the classification", n, err)
}

// plan is what a sign-in of a stored principal changes.
type plan struct {
	before   serviceclass.Principal
	decision serviceclass.Decision
	// kept reports a username that changed and that the store does not store.
	kept bool
	// rename reports a username that the store stores.
	rename bool
}

// writes reports whether the sign-in changes a row or needs an entry.
func (p *plan) writes() bool {
	return p.rename || p.kept || p.decision.Outcome() == serviceclass.OutcomeClassified
}

// planSignIn reads the principal with the subject and the rules, and runs the
// decision.
func planSignIn(ctx context.Context, tx Tx, subject string, s SignIn) (plan, error) {
	var none plan

	row, p, err := signInPrincipal(ctx, tx, subject)
	if err != nil {
		return none, err
	}

	rules, err := ListRules(ctx, tx)
	if err != nil {
		return none, err
	}

	d, err := s.Decide(s.Try, rules, p)
	if err != nil {
		return none, err
	}

	// A service principal that the API made has no external values, and a
	// sign-in gives it none.
	stores := row.Record.Kind == principal.KindPerson || !p.Fields().Classification.IsZero()
	renamed := stores && s.Try.Username != "" && s.Try.Username != row.Username
	unread := len(rules.Unread) > 0

	return plan{before: p, decision: d, kept: renamed && unread, rename: renamed && !unread}, nil
}

// signInPrincipal reads the principal with the subject. It refuses one that no
// rule may change.
func signInPrincipal(
	ctx context.Context, tx PrincipalReads, subject string,
) (PrincipalRow, serviceclass.Principal, error) {
	var none serviceclass.Principal

	row, found, err := tx.BySubject(ctx, subject)
	if err != nil {
		return row, none, storeerr.Step("select the external principal", err)
	}

	if !found {
		return row, none, serviceclass.ErrPrincipalNotFound
	}

	err = row.classifiable()
	if err != nil {
		return row, none, err
	}

	if !row.external() {
		return row, none, serviceclass.ErrPrincipalNotFound
	}

	p, err := principalOf(row)

	return row, p, err
}

// PreviewSignIn runs the decision for the stored principal in a read
// transaction. It returns false when the sign-in changes something: the adapter
// then runs Apply in a write transaction.
func PreviewSignIn(ctx context.Context, tx Tx, subject string, s SignIn) (serviceclass.SignInResult, bool, error) {
	pl, err := planSignIn(ctx, tx, subject, s)
	if err != nil || pl.writes() {
		return serviceclass.SignInResult{}, false, err
	}

	if err := checkOutcome(pl.before, pl.decision); err != nil {
		return serviceclass.SignInResult{}, false, err
	}

	return unchanged(&pl), true, nil
}

// nothingEnded is the Ended of a sign-in that classified no existing person.
func nothingEnded() serviceclass.Ended {
	return serviceclass.Ended{
		Agents: nil, Sessions: 0, Tokens: 0, Groups: 0, Grants: 0, Triggers: 0, RunningJobs: 0, WaitingJobs: 0,
	}
}

func unchanged(pl *plan) serviceclass.SignInResult {
	return serviceclass.SignInResult{
		Principal: pl.before, Decision: pl.decision, Ended: nothingEnded(), UsernameKept: false,
	}
}

// checkOutcome returns an error for a decision that does not fit the stored
// kind.
func checkOutcome(p serviceclass.Principal, d serviceclass.Decision) error {
	// Defense in depth: ClassifySignIn gives the outcome of the stored kind. This
	// check stays so that a caller never reads the outcome "person" for a service
	// principal, whatever the decision is.
	person := p.Fields().Record.Kind == principal.KindPerson

	switch d.Outcome() {
	case serviceclass.OutcomePerson, serviceclass.OutcomeClassified:
		if !person {
			return fmt.Errorf("%w: the principal is a service principal", errOutcome)
		}
	case serviceclass.OutcomeService:
		if person {
			return fmt.Errorf("%w: the principal is a person", errOutcome)
		}
	default:
		return errOutcome
	}

	return nil
}

// Apply runs the sign-in of the stored principal with the subject in a write
// transaction. It reads the principal and the rules again, because another
// write can commit after PreviewSignIn. It returns ErrUnchanged with the result
// when there is nothing left to change.
func Apply(
	ctx context.Context, tx Tx, subject string, s SignIn, e *audit.Entry,
) (serviceclass.SignInResult, error) {
	var none serviceclass.SignInResult

	pl, err := planSignIn(ctx, tx, subject, s)
	if err != nil {
		return none, err
	}

	err = checkOutcome(pl.before, pl.decision)
	if err != nil {
		return none, err
	}

	if !pl.writes() {
		return unchanged(&pl), ErrUnchanged
	}

	f := pl.before.Fields()
	e.Object = principal.Ref(f.Record.ID)

	if pl.decision.Outcome() == serviceclass.OutcomeClassified {
		return classify(ctx, tx, &pl, s.Try.Username, e)
	}

	if pl.kept {
		// The text says that the username is another one. The first sign-in
		// after the repair of the rules stores it.
		addChanges(e, added("usernameKept", "a service classification rule is not readable"))

		out := unchanged(&pl)
		out.UsernameKept = true

		return out, nil
	}

	after, err := principalAfter(f.Record, f.Classification, f.OwnerID, s.Try.Username, f.SignedIn)
	if err != nil {
		return none, err
	}

	n, err := tx.PutUsername(ctx, f.Record.ID, s.Try.Username)
	err = oneRow("store the username", n, err)
	if err != nil {
		return none, err
	}

	describeDecision(e, f.Username, s.Try.Username, pl.decision)

	return serviceclass.SignInResult{
		Principal: after, Decision: pl.decision, Ended: nothingEnded(), UsernameKept: false,
	}, nil
}

// classify makes the person of pl a service principal and ends its access. A
// refusal names the rule and the principal.
func classify(
	ctx context.Context, tx Tx, pl *plan, username string, e *audit.Entry,
) (serviceclass.SignInResult, error) {
	var none serviceclass.SignInResult

	f := pl.before.Fields()
	c := pl.decision.Classification()
	record := f.Record
	record.Kind = principal.KindService
	record.UpdatedAt = e.At.UTC()

	after, err := principalAfter(record, c, "", username, f.SignedIn)
	if err != nil {
		return none, err
	}

	var ended serviceclass.Ended

	err = tx.KeepSiteAdministrator(ctx, func() error {
		var changeErr error

		ended, changeErr = endPerson(ctx, tx, after, codec.Millis(e.At))

		return changeErr
	})
	if err != nil {
		return none, &serviceclass.ClassifyError{Err: err, RuleID: c.RuleID(), PrincipalID: record.ID}
	}

	addChanges(e, changed("kind", string(f.Record.Kind), string(principal.KindService)))
	describeDecision(e, f.Username, username, pl.decision)
	describeEnded(e, &ended)

	return serviceclass.SignInResult{
		Principal: after, Decision: pl.decision, Ended: ended, UsernameKept: false,
	}, nil
}

// endPerson stores the classification of p, changes the kind, ends the sessions
// and revokes the tokens.
func endPerson(ctx context.Context, tx Tx, p serviceclass.Principal, atMs int64) (serviceclass.Ended, error) {
	var none serviceclass.Ended

	id := p.Fields().Record.ID

	if err := putValues(ctx, tx, p); err != nil {
		return none, err
	}

	n, err := tx.MakeService(ctx, id, atMs)
	if err != nil {
		return none, storeerr.Step("change the kind of the principal", err)
	}

	if n != 1 {
		return none, serviceclass.ErrNotClassifiable
	}

	sessions, err := tx.EndSessions(ctx, id, atMs)
	if err != nil {
		return none, storeerr.Step("end the sessions", err)
	}

	tokens, err := tx.RevokeTokens(ctx, id, atMs)
	if err != nil {
		return none, storeerr.Step("revoke the personal tokens", err)
	}

	kept, err := tx.Kept(ctx, id, atMs)
	if err != nil {
		return none, storeerr.Step("count the access of the principal", err)
	}

	agents, err := tx.AgentsWithNoSponsor(ctx, id)
	if err != nil {
		return none, storeerr.Step("select the agents with no active sponsor", err)
	}

	return serviceclass.Ended{
		Agents: agents, Sessions: sessions, Tokens: tokens, Groups: kept.Groups, Grants: kept.Grants,
		Triggers: kept.Triggers, RunningJobs: kept.RunningJobs, WaitingJobs: kept.WaitingJobs,
	}, nil
}

// describeDecision adds the username and the rule of a decision to e.
func describeDecision(e *audit.Entry, old, username string, d serviceclass.Decision) {
	if username != "" && username != old {
		addChanges(e, changed("externalUsername", old, username))
	}

	if c := d.Classification(); !c.IsZero() {
		addChanges(e, added("classificationRule", string(c.RuleID())))
	}

	if id := d.PassedRule(); id != "" {
		addChanges(e, added("matchedRuleNotApplied", string(id)))
	}
}

// describeEnded adds what a classification ended and left to e.
func describeEnded(e *audit.Entry, ended *serviceclass.Ended) {
	agents, complete := idList(ended.Agents)

	addChanges(
		e,
		count("sessionsEnded", ended.Sessions), count("personalTokensRevoked", ended.Tokens),
		count("groups", ended.Groups), count("grants", ended.Grants), count("savedTriggers", ended.Triggers),
		count("runningJobs", ended.RunningJobs), count("waitingJobs", ended.WaitingJobs),
		added("agentsWithNoSponsor", agents), added("agentsWithNoSponsorComplete", strconv.FormatBool(complete)),
	)
}

func count(key string, n int64) audit.Change {
	return added(key, strconv.FormatInt(n, 10))
}

// oneRow returns the error of a statement that must change one row.
func oneRow(step string, n int64, err error) error {
	if err != nil {
		return storeerr.Step(step, err)
	}

	if n != 1 {
		return fmt.Errorf("%s: %w: the statement changed %d rows", step, serviceclass.ErrNotClassifiable, n)
	}

	return nil
}
