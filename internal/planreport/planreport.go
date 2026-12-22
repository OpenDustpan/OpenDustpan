// Package planreport makes the texts that a review request shows about the
// plans of its stacks and workspaces: the plan comment, the summary check and
// one check for each unit.
//
// The package has no field for a value of a resource, so no value and no secret
// can reach a comment through it. It calls no Git host.
package planreport

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/reviewrequest"
)

const (
	// SummaryContext is the name of the summary check. A branch rule of the Git
	// host can require it, so it never changes.
	SummaryContext = "opendustpan/plans"
	// CommentMarker is the key of the plan comment. See forge.CommentRequest.
	CommentMarker = "plan"
	// MaxCommentBytes is the most bytes of the text of the plan comment.
	MaxCommentBytes = 60_000
	// MaxUnits is the most units of one report.
	MaxUnits = 1000

	maxIDBytes      = 128
	maxNameBytes    = 512
	maxAddressBytes = 4096
	// maxApproversBytes leaves room for the rest of the text of a check.
	maxApproversBytes = 80
	ellipsis          = "..."
)

// ErrInvalid reports a unit that no report can show.
var ErrInvalid = errors.New("planreport: invalid value")

// State is the state of the plan of one unit. The zero value is not valid.
type State string

// The states of a plan.
const (
	// StateRunning is a plan that is not at its end.
	StateRunning State = "running"
	// StateChanged is a plan that ended and has changes.
	StateChanged State = "changed"
	// StateUnchanged is a plan that ended and has no change.
	StateUnchanged State = "unchanged"
	// StateFailed is a plan that ended with an error.
	StateFailed State = "failed"
	// StateMissing is a unit that the review request touches and that has no
	// plan, for example because the start was refused.
	StateMissing State = "missing"
	// StateNeedsApproval is a unit whose plan does not start before a person
	// approves the preview of an untrusted ref. Unit.Approvers says who can.
	StateNeedsApproval State = "needs-approval"
)

// Change is one resource that a plan changes.
type Change struct {
	Address string
	Kind    reviewrequest.OperationKind
}

// Unit is the result of the plan of one stack or workspace.
type Unit struct {
	// ID is the stable ID of the unit. It gives the order of the rows.
	ID string
	// Name is the name that a person knows, with its namespace.
	Name  string
	State State
	// Changes are the resources that the plan changes. Only a unit in
	// StateChanged has them.
	Changes []Change
	// OutputsOnly is true for a unit in StateChanged whose plan changes only
	// outputs. A changed unit with no Changes and with false is an error, so that
	// a list that the caller could not read is never shown as empty.
	OutputsOnly bool
	// Approvers says who can approve the preview, for example "a person with the
	// role operator". Only a unit in StateNeedsApproval has it.
	Approvers string
	// ApprovalDue is true when the apply waits for an approval. Only a unit in
	// StateChanged has it. It does not change the state of a check. The approval blocks the apply.
	ApprovalDue bool
	// URL is the https or http address of the change order or of the job.
	URL string
}

// Report is the checked results of the plans of one commit. Only New and NoUnits
// make a valid one.
type Report struct {
	commit string
	units  []Unit
}

// NoUnits returns the report of a commit that affects no stack and no workspace.
// Its check is a success, so call it only after the match of the push ended with
// no error and with no unit.
func NoUnits(commit string) (*Report, error) {
	if err := forge.ValidateCommitID(commit); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return &Report{commit: commit, units: nil}, nil
}

// New checks units and returns the report of commit, with the units in the order
// of their IDs. It returns an error that wraps ErrInvalid. It refuses an empty
// list: a list that is empty by mistake must not give a check that passes. See
// NoUnits.
func New(commit string, units []Unit) (*Report, error) {
	if err := forge.ValidateCommitID(commit); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if len(units) == 0 || len(units) > MaxUnits {
		return nil, fmt.Errorf("%w: a report has 1 to %d units, and this one has %d", ErrInvalid, MaxUnits, len(units))
	}

	sorted := slices.Clone(units)
	slices.SortFunc(sorted, func(a, b Unit) int { return cmp.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) })

	// The name of a check is not case-sensitive on each Git host, so two IDs that
	// differ only in case are one ID here.
	for i := range sorted {
		if err := sorted[i].check(); err != nil {
			return nil, err
		}

		if i > 0 && strings.EqualFold(sorted[i-1].ID, sorted[i].ID) {
			return nil, fmt.Errorf("%w: the unit %q is in the report two times", ErrInvalid, sorted[i].ID)
		}

		sorted[i].Changes = slices.Clone(sorted[i].Changes)
	}

	return &Report{commit: commit, units: sorted}, nil
}

// check returns an error that wraps ErrInvalid for a unit that no report shows.
func (u *Unit) check() error {
	if !ident.Valid(u.ID, maxIDBytes) {
		return fmt.Errorf("%w: a unit needs a stable ID of at most %d bytes", ErrInvalid, maxIDBytes)
	}

	if u.Name == "" || len(u.Name) > maxNameBytes || !utf8.ValidString(u.Name) || ident.HasHidden(u.Name) {
		return fmt.Errorf("%w: the unit %q needs a name of 1 to %d bytes with no control character",
			ErrInvalid, u.ID, maxNameBytes)
	}

	if u.stateText("") == "" {
		return fmt.Errorf("%w: the state %q of the unit %q is not known", ErrInvalid, u.State, u.ID)
	}

	if err := u.checkApprovers(); err != nil {
		return err
	}

	if err := u.checkChanges(); err != nil {
		return err
	}

	return checkURL(u.URL)
}

// checkChanges returns an error that wraps ErrInvalid for changes that do not fit
// the state.
func (u *Unit) checkChanges() error {
	if u.State != StateChanged && (len(u.Changes) > 0 || u.OutputsOnly || u.ApprovalDue) {
		return fmt.Errorf("%w: the unit %q has changes or an approval that is due, and its state is %s",
			ErrInvalid, u.ID, u.State)
	}

	if u.State == StateChanged && u.OutputsOnly != (len(u.Changes) == 0) {
		return fmt.Errorf("%w: the unit %q must have changed resources or only changed outputs", ErrInvalid, u.ID)
	}

	for i := range u.Changes {
		if err := u.Changes[i].check(); err != nil {
			return fmt.Errorf("the unit %q: %w", u.ID, err)
		}
	}

	return nil
}

// checkApprovers returns an error that wraps ErrInvalid for a unit that needs an
// approval and does not say who can give it, and for the reverse.
func (u *Unit) checkApprovers() error {
	if (u.State == StateNeedsApproval) != (strings.TrimSpace(u.Approvers) != "") ||
		len(u.Approvers) > maxApproversBytes ||
		!utf8.ValidString(u.Approvers) ||
		ident.HasHidden(u.Approvers) {
		return fmt.Errorf(
			"%w: the unit %q must say who can approve, in at most %d bytes, only when it needs an approval",
			ErrInvalid,
			u.ID,
			maxApproversBytes,
		)
	}

	return nil
}

// check returns an error that wraps ErrInvalid for a change with an unknown kind
// or with an address that is empty or too long.
func (c Change) check() error {
	if kindWord(c.Kind) == "" || c.Address == "" || len(c.Address) > maxAddressBytes {
		return fmt.Errorf(
			"%w: a change needs a known kind and an address of 1 to %d bytes",
			ErrInvalid,
			maxAddressBytes,
		)
	}

	return nil
}

// checkURL refuses an address that is not a plain web address. A script address
// or an address with a password never becomes a link. The rules for an https
// address are the rules of forge.ValidateStatus.
func checkURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("%w: a unit needs an address", ErrInvalid)
	}

	target := raw
	if rest, ok := strings.CutPrefix(raw, "http://"); ok {
		target = "https://" + rest
	}

	probe := forge.Status{State: forge.StatusPending, Context: SummaryContext, Description: "", TargetURL: target}
	if err := forge.ValidateStatus(probe); err != nil {
		return fmt.Errorf("%w: the address of a unit must be an https or http address with a host, "+
			"no user name and no fragment: %w", ErrInvalid, err)
	}

	return nil
}

// Summary returns the summary check. It is pending while a plan runs or waits for
// a preview approval, also when another plan failed. Then it is a failure when a
// plan failed or is missing. Else it is a success. The zero value of Report is a
// failure.
func (r *Report) Summary() forge.Status {
	t := r.tally()
	s := forge.Status{
		State: forge.StatusSuccess, Context: SummaryContext, Description: r.headline(t.approvers), TargetURL: "",
	}

	switch {
	case r.commit == "":
		s.State = forge.StatusFailure
	case t.waiting+t.running > 0:
		s.State = forge.StatusPending
	case t.bad == 1:
		s.State, s.Description = forge.StatusFailure, fitDescription("No good plan: ", t.firstBad, "")
	case t.bad > 1:
		s.State = forge.StatusFailure
		s.Description = fitDescription("No good plan: ", t.firstBad, fmt.Sprintf(" and %d more", t.bad-1))
	default:
	}

	return s
}

// UnitChecks returns one check for each unit. The context has the stable ID of
// the unit, so a rename of the unit does not make a second check.
func (r *Report) UnitChecks() []forge.Status {
	out := make([]forge.Status, 0, len(r.units))

	for i := range r.units {
		u := &r.units[i]
		s := forge.Status{
			State: u.status(), Context: SummaryContext + "/" + u.ID,
			Description: fitDescription("", u.Name, ": "+u.stateText(u.Approvers)), TargetURL: "",
		}

		// The Git host takes only an https address in a check. The comment has the
		// link for a server with http.
		if !strings.HasPrefix(u.URL, "http://") {
			s.TargetURL = u.URL
		}

		out = append(out, s)
	}

	return out
}

// tally is how many units run, wait for a preview approval and have no good plan.
type tally struct {
	running, waiting, bad int
	// approvers says who can approve the first unit that waits, and firstBad is
	// the name of the first unit with no good plan.
	approvers, firstBad string
	// moreApprovers is true when the units that wait have different approvers.
	moreApprovers bool
}

func (r *Report) tally() tally {
	t := tally{running: 0, waiting: 0, bad: 0, approvers: "", firstBad: "", moreApprovers: false}

	for i := range r.units {
		u := &r.units[i]

		switch {
		case u.State == StateNeedsApproval:
			t.approvers = cmp.Or(t.approvers, u.Approvers)
			t.moreApprovers = t.moreApprovers || t.approvers != u.Approvers
			t.waiting++
		case u.status() == forge.StatusPending:
			t.running++
		case u.status() == forge.StatusFailure:
			t.firstBad = cmp.Or(t.firstBad, u.Name)
			t.bad++
		default:
		}
	}

	return t
}

// headline is the result in at most the bytes of a description, with no name of
// a unit. approvers says who can approve the first unit that waits.
func (r *Report) headline(approvers string) string {
	t := r.tally()

	switch {
	case r.commit == "":
		return "The server has no result."
	case t.moreApprovers:
		return fmt.Sprintf("%d of %d wait for a preview approval by %s and others.", t.waiting, len(r.units), approvers)
	case t.waiting > 0:
		return fmt.Sprintf("%d of %d wait for a preview approval by %s.", t.waiting, len(r.units), approvers)
	case t.running > 0:
		return fmt.Sprintf("%d of %d plans still run.", t.running, len(r.units))
	case t.bad > 0:
		return fmt.Sprintf("%d of %d stacks and workspaces have no good plan.", t.bad, len(r.units))
	case len(r.units) == 0:
		return "No stacks or workspaces affected"
	default:
		return fmt.Sprintf("Plans that succeeded: %d. This is not an approval.", len(r.units))
	}
}

// status returns the state of the check of u. An unknown state is a failure.
func (u *Unit) status() forge.StatusState {
	if u.State == StateRunning || u.State == StateNeedsApproval {
		return forge.StatusPending
	}

	if u.State == StateChanged || u.State == StateUnchanged {
		return forge.StatusSuccess
	}

	return forge.StatusFailure
}

// fitDescription puts name between before and after, and cuts name so that the
// text fits in the description of a check.
func fitDescription(before, name, after string) string {
	room := forge.MaxStatusDescriptionBytes - len(before) - len(after)
	if len(name) > room {
		name = cutText(name, room-len(ellipsis)) + ellipsis
	}

	return before + name + after
}

// cutText returns the start of s with at most n bytes and no part of a character.
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}

	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}

	return s[:n]
}

// stateText is the state as a person reads it, or empty for an unknown state.
// approvers is u.Approvers, or its encoded form for a comment.
func (u *Unit) stateText(approvers string) string {
	switch u.State {
	case StateRunning:
		return "the plan runs"
	case StateChanged:
		return "changes"
	case StateUnchanged:
		return "no changes"
	case StateFailed:
		return "the plan failed"
	case StateMissing:
		return "no plan started"
	case StateNeedsApproval:
		return "waits for a preview approval by " + approvers
	default:
		return ""
	}
}

// kindWord returns the word for a kind of change, or empty for an unknown kind.
func kindWord(k reviewrequest.OperationKind) string {
	switch k {
	case reviewrequest.OperationCreate:
		return "create"
	case reviewrequest.OperationUpdate:
		return "update"
	case reviewrequest.OperationDelete:
		return "delete"
	case reviewrequest.OperationReplaceCreateFirst, reviewrequest.OperationReplaceDeleteFirst:
		return "replace"
	default:
		return ""
	}
}
