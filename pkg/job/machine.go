package job

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/identity"
)

var (
	// ErrMachineNotNamed reports an approval by a machine that no waiting
	// requirement names by its stable ID. A *DeniedError always wraps it with
	// ErrNoRequirement, so it is also identity.ErrDenied.
	ErrMachineNotNamed = errors.New("no requirement names this machine by its stable ID")
	// ErrHumansOnly reports that a requirement names the principal but
	// accepts only an approval from a person in a session.
	ErrHumansOnly = errors.New("the requirement accepts only a person in a session")
	// ErrMachineWindow reports an approval by a machine that only requirements
	// with a fresh window name. A machine never gives a fresh step. ErrAuthStale
	// is always wrapped with it.
	ErrMachineWindow = errors.New("a requirement with a fresh window accepts no machine")
	// ErrApproverCredential reports an approval with a credential that never
	// approves a job: a job token, the trust token of a workload, or a
	// credential that the server does not know. A *DeniedError always wraps it.
	ErrApproverCredential = errors.New("this credential cannot approve a job")
)

// ApprovesAsPerson reports whether p can approve a job as a person: a person in a
// console session. With ApprovesAsMachine it is an allowlist of the kind and the
// credential. A caller that passes neither never approves.
func ApprovesAsPerson(p identity.Principal) bool {
	return credentialOf(p) == identity.CredentialSession && p.Kind == identity.KindPerson && p.TokenID == ""
}

// ApprovesAsMachine reports whether p can approve a job as a machine: a service
// principal, or a person, with an access token. It approves only when the
// requirement names its stable ID. An empty credential counts as an access
// token, as in the identity package. An unknown kind has no stored record that a
// requirement can name, so it is refused.
func ApprovesAsMachine(p identity.Principal) bool {
	return credentialOf(p) == identity.CredentialAccessToken &&
		(p.Kind == identity.KindPerson || p.Kind == identity.KindService)
}

// credentialOf returns the credential of p, with empty as an access token.
func credentialOf(p identity.Principal) identity.Credential {
	if p.Credential == "" {
		return identity.CredentialAccessToken
	}

	return p.Credential
}

// NamesMachine reports whether g is an approval gate that names the machine
// with this stable ID.
func (g Gate) NamesMachine(id string) bool {
	return typeOf(g.Type) == GateApproval && id != "" && slices.Contains(g.MachineIDs, id)
}

// AcceptsMachine reports whether the machine with this stable ID can fill a
// slot of g. The gate must name it, allow machines and have no window. The window
// decides, whatever the installation setting freshAuthEnabled says, so that the
// setting never changes who may approve.
func (g Gate) AcceptsMachine(id string) bool {
	return g.NamesMachine(id) && !g.HumansOnly && !g.FreshAuth.Set
}

// MachinesOnly reports whether g is an approval gate that names machines and no
// user, group or unit owner. No person fills a slot of it.
func (g Gate) MachinesOnly() bool {
	return typeOf(g.Type) == GateApproval && len(g.MachineIDs) > 0 && !g.UnitOwners &&
		len(g.Users)+len(g.UserIDs)+len(g.Groups)+len(g.GroupIDs) == 0
}

// Machine reports whether a machine gave the verdict: the request had an
// access token.
func (a Approval) Machine() bool {
	return a.Credential == identity.CredentialAccessToken
}

// MachineRefusal returns the error for a machine that no gate of gates accepts:
// a humans-only rule, a fresh window or no entry for the machine.
func MachineRefusal(id string, gates []Gate, unit identity.Object) error {
	named := slices.DeleteFunc(slices.Clone(gates), func(g Gate) bool { return !g.NamesMachine(id) })
	if i := slices.IndexFunc(named, func(g Gate) bool { return g.HumansOnly }); i >= 0 {
		return &DeniedError{
			Action: ActionJobApprove, Object: unit,
			Err: fmt.Errorf("%w: %w: %w: ask an eligible person to approve %s in a console session",
				identity.ErrDenied, ErrNoRequirement, ErrHumansOnly, requirementNames(named[i:i+1])),
		}
	}

	if len(named) > 0 {
		return fmt.Errorf("%w: %w: clear freshAuthSeconds of %s, or name the machine in a requirement of its own",
			ErrAuthStale, ErrMachineWindow, requirementNames(named))
	}

	fix := "this principal has no stored ID"
	if id != "" {
		fix = fmt.Sprintf(
			"add %s to machineIds of %s, or approve in a console session",
			clip(id),
			requirementNames(gates),
		)
	}

	return &DeniedError{
		Action: ActionJobApprove, Object: unit,
		Err: fmt.Errorf("%w: %w: %w: %s", identity.ErrDenied, ErrNoRequirement, ErrMachineNotNamed, fix),
	}
}

// checkMachine refuses the approval of a machine for a job that it started, and
// for a phase whose gates do not accept it. It sets ap.For to the gates that
// accept it, and ap.MachineID to its stable ID. No setting of a gate lets a
// machine approve its own job.
//
// Defense in depth: the HTTP handler, the job store and the count of the gates
// check the machine too. This check stays so that another caller cannot skip
// it. It does not rely on them.
func (s *service) checkMachine(ctx context.Context, j *Job, a Actor, gates []Gate, ap *Approval) error {
	if isStarter(j, a) {
		return fmt.Errorf("%w: a machine never approves a job that it started", ErrSelfApproval)
	}

	if approvedAlready(&j.Phases[j.Current], a.Principal.Subject) {
		return fmt.Errorf("%w: wait for the other approvers", ErrAlreadyApproved)
	}

	id, err := s.machineID(ctx, a.Principal.Subject)
	if err != nil {
		return &DeniedError{Action: ActionJobApprove, Object: j.Spec.Unit, Err: err}
	}

	var holding []string

	for i := range gates {
		// Defense in depth: a damaged list of IDs never admits an approver.
		if err := checkApproverIDs(&gates[i]); err != nil {
			return &DeniedError{Action: ActionJobApprove, Object: j.Spec.Unit, Err: err}
		}

		if gates[i].AcceptsMachine(id) {
			holding = append(holding, gates[i].Name)
		}
	}

	if len(holding) == 0 {
		return MachineRefusal(id, gates, j.Spec.Unit)
	}

	ap.For, ap.MachineID = holding, id

	return nil
}

// machineID returns the stable ID of the enabled principal with this subject,
// or an empty ID for none.
func (s *service) machineID(ctx context.Context, subject string) (string, error) {
	if s.principals == nil {
		return "", fmt.Errorf("%w: this server cannot read principal IDs", identity.ErrDenied)
	}

	id, err := s.principals.IDOf(ctx, subject)
	if err != nil {
		return "", fmt.Errorf("%w: read the ID of the approver: %w", identity.ErrDenied, err)
	}

	return id, nil
}

// admits reports whether g accepts the approver of a, by the credential that
// the approval records. A person in a session fills a slot unless the person
// started the job and g does not allow it. A machine fills a slot only when g
// accepts it by its stable ID, and never for its own job. A gate that names
// machines only accepts no person. Another credential fills none.
//
// Defense in depth: the HTTP handler, the service and the job store check the
// approver when the approval is recorded. This check stays so that a stored
// approval of a restored or damaged job fills no slot that the rule does not
// give. It relies on none of them.
func (g Gate) admits(a *Approval, startedBy string) bool {
	// Defense in depth: the service and the recheck refuse a gate with a damaged
	// list too. This check stays so that such a gate counts no approval.
	if checkApproverIDs(&g) != nil {
		return false
	}

	if a.Machine() {
		return a.Subject != startedBy && g.AcceptsMachine(a.MachineID)
	}

	return a.Credential == identity.CredentialSession && a.MachineID == "" && !g.MachinesOnly() &&
		(a.Subject != startedBy || g.AllowSelf)
}

// credentialName returns the name of a credential for an error text.
func credentialName(p identity.Principal) string {
	return strings.ReplaceAll(clip(string(credentialOf(p))), "-", " ")
}
