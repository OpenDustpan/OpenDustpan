package principal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// AgentSubject is the subject of the one agent record that the model
// connect request makes: Dusty. ValidateSubject refuses it for any other
// kind, and ValidateAgentRecord refuses any other subject for the kind
// agent.
const AgentSubject = "dusty"

// AgentInput names the fields of a new agent record. Subject is dusty, the
// one agent that a maker makes. Sponsors holds 1 to 5 sponsors: persons that
// are not disabled. FallbackGroup is empty at the connect and changes with a
// later change. Creator is the sponsor that makes the record.
type AgentInput struct {
	Subject       string
	Sponsors      []string
	FallbackGroup string
	Creator       string
}

// AgentRecord is the stored agent record of one principal of the kind
// agent: its fallback group, its creator and its time. PrincipalID is the
// ID of the principal row, and the primary key of the record.
type AgentRecord struct {
	PrincipalID     string
	FallbackGroupID string
	CreatorID       string
	CreatedAt       time.Time
}

// AgentSponsor is one stored sponsor of an agent record: the person
// SponsorID that answers for the agent, added by AddedBy at AddedAt.
type AgentSponsor struct {
	PrincipalID string
	SponsorID   string
	AddedBy     string
	AddedAt     time.Time
}

// AgentStore keeps the agent records and their sponsors. CreateAgentRecord
// stores the principal p, the record and each sponsor in one transaction,
// with one audit entry, and reads each sponsor in that transaction: a person
// that is not disabled. It refuses 0 or more than 5 sponsors, a repeated
// sponsor, a sponsor that is not a person or that is disabled, and a second
// subject dusty, and changes nothing then. AppendServer writes the denied
// entry of a refused CreateAgent in the scope audit.ServerScope.
type AgentStore interface {
	audit.ServerStore

	// CreateAgentRecord persists the principal p of the kind agent, the
	// record and the sponsors, with the entry e. It returns ErrAlreadyExists
	// when the ID or the subject is taken, or when the agent record exists,
	// and ErrInvalid when the sponsors fail ValidateAgentRecord or a sponsor
	// is not a person that is not disabled.
	CreateAgentRecord(
		ctx context.Context, p Principal, sponsors []AgentSponsor, record AgentRecord, e audit.Entry,
	) error
	// GetAgentRecord returns the agent record of the principal principalID
	// with its sponsors, or ErrNotFound when the principal has no agent
	// record.
	GetAgentRecord(ctx context.Context, principalID string) (AgentRecord, []AgentSponsor, error)
}

// ValidateAgentRecord reports whether in holds a usable agent record: the
// subject dusty, 1 to 5 sponsors with no repeat, each a principal ID, a
// fallback group that is empty or a group ID, and a creator that is a
// principal ID. CreateAgent and agent.ConnectModel call it, so the rules
// live in one function. It reads no store: the sponsor is a person that is
// not disabled is the store transaction's to check.
func ValidateAgentRecord(in AgentInput) error {
	if in.Subject != AgentSubject {
		return fmt.Errorf("%w: the agent subject is %q, want %q", ErrInvalid, in.Subject, AgentSubject)
	}

	if err := ValidateAgentSponsors(in.Sponsors); err != nil {
		return err
	}

	if in.FallbackGroup != "" && !isGroupID(in.FallbackGroup) {
		return fmt.Errorf("%w: the fallback group %q is not a group ID", ErrInvalid, in.FallbackGroup)
	}

	if !isPrincipalID(in.Creator) {
		return fmt.Errorf("%w: the creator %q is not a principal ID", ErrInvalid, in.Creator)
	}

	return nil
}

// ValidateAgentSponsors reports whether sponsors holds 1 to 5 distinct
// principal IDs. It is the one copy of the sponsor rules:
// ValidateAgentRecord and the connect write call it. The error wraps
// ErrAgentSponsorInvalid and ErrInvalid.
func ValidateAgentSponsors(sponsors []string) error {
	if len(sponsors) < 1 || len(sponsors) > 5 {
		return fmt.Errorf("%w: %w: the agent names %d sponsors, want 1 to 5",
			ErrInvalid, ErrAgentSponsorInvalid, len(sponsors))
	}

	seen := map[string]bool{}

	for _, id := range sponsors {
		if seen[id] {
			return fmt.Errorf("%w: %w: the sponsor %q is repeated", ErrInvalid, ErrAgentSponsorInvalid, id)
		}

		seen[id] = true

		if !isPrincipalID(id) {
			return fmt.Errorf("%w: %w: the sponsor %q is not a principal ID", ErrInvalid, ErrAgentSponsorInvalid, id)
		}
	}

	return nil
}

// isPrincipalID reports whether id has the shape of a principal ID.
func isPrincipalID(id string) bool {
	return strings.HasPrefix(id, IDPrefix) && len(id) > len(IDPrefix)
}

// isGroupID reports whether id has the shape of a group ID.
func isGroupID(id string) bool {
	return strings.HasPrefix(id, groupIDPrefix) && len(id) > len(groupIDPrefix)
}

// CreateAgent validates and stores a new agent record, with the entry e.
// Only Dusty has a maker: the subject is dusty. The creator and the sponsors
// come from the caller, never from the request body of a route: the model
// connect request passes the administrator. CreatePrincipal keeps refusing
// the kind agent. CreateAgent writes the audit entries itself: the entry e
// with the record on success, and one entry of the outcome denied, with the
// cause, for each refusal, through the AppendServer method of the store. A
// refusal changes no record, so the denied entry is the only write. If the
// append fails, the error joins the refusal. The model connect service in
// internal/agent does not call CreateAgent: it calls ValidateAgentRecord
// itself and writes a denied entry for each refusal.
func (s *Service) CreateAgent(ctx context.Context, e audit.Entry, in AgentInput) (Principal, error) {
	if err := identity.RefuseJobChange(e.JobID); err != nil {
		return Principal{}, err
	}

	if err := ValidateAgentRecord(in); err != nil {
		return Principal{}, s.refuseAgent(ctx, e, "the agent record is not valid", err)
	}

	at := s.Now()
	p := Principal{
		CreatedAt:   at,
		UpdatedAt:   at,
		DisabledAt:  time.Time{},
		ID:          s.newID(principalIDPrefix),
		Subject:     in.Subject,
		DisplayName: in.Subject,
		Kind:        KindAgent,
		Source:      SourceLocal,
		Namespace:   "", GroupCount: 0, BreakGlass: false, name: "",
	}

	record := AgentRecord{
		PrincipalID:     p.ID,
		FallbackGroupID: in.FallbackGroup,
		CreatorID:       in.Creator,
		CreatedAt:       at,
	}

	sponsors := make([]AgentSponsor, 0, len(in.Sponsors))
	for _, id := range in.Sponsors {
		sponsors = append(sponsors, AgentSponsor{
			PrincipalID: p.ID,
			SponsorID:   id,
			AddedBy:     in.Creator,
			AddedAt:     at,
		})
	}

	if err := s.store.CreateAgentRecord(ctx, p, sponsors, record, change(e, at, Ref(p.ID))); err != nil {
		return Principal{}, s.refuseAgent(ctx, e, "the store refused the agent record",
			fmt.Errorf("create agent %q: %w", in.Subject, err))
	}

	return p, nil
}

// refuseAgent appends the entry of a refused CreateAgent, with the cause, and
// returns err. The entry holds no value of the input: the input is untrusted.
// A failed append joins its error to err.
func (s *Service) refuseAgent(ctx context.Context, e audit.Entry, cause string, err error) error {
	return s.refuse(ctx, e, "agent:"+AgentSubject, cause, err)
}

// refuse appends one entry of the outcome denied on object, with the cause,
// in the scope of the installation, and returns err. A refusal changes no
// record, so the entry is the only write. A failed append joins its error to
// err. The object and the cause hold no value of the input.
func (s *Service) refuse(ctx context.Context, e audit.Entry, object, cause string, err error) error {
	e.At = s.Now()
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeDenied
	e.Object = object
	e.Changes = []audit.Change{{Key: "cause", Old: nil, New: cause, Layer: "", TakesEffect: ""}}

	if _, appendErr := s.store.AppendServer(ctx, e); appendErr != nil {
		return errors.Join(err, fmt.Errorf("append the audit entry of a refused agent record: %w", appendErr))
	}

	return err
}
