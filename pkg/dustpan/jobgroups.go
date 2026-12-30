package dustpan

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
)

// errNoPrincipalStore reports a server whose store keeps no principals, so the
// service cannot read principal IDs or group memberships.
var errNoPrincipalStore = errors.New("the store of this server keeps no principals")

// JobApprovalReaders supplies the readers that a job service needs to
// check approval requirements against a principal store.
type JobApprovalReaders struct {
	Groups     job.GroupReader
	Principals job.PrincipalIDs
}

// NewJobApprovalReaders uses the same store for group and named user checks.
func NewJobApprovalReaders(store principal.Store) JobApprovalReaders {
	reader := jobGroups{principals: store}

	return JobApprovalReaders{Groups: reader, Principals: reader}
}

// jobGroups implements job.GroupReader and job.PrincipalIDs over the
// principal store.
type jobGroups struct {
	principals principal.Store
}

var (
	_ job.GroupReader  = jobGroups{principals: nil}
	_ job.PrincipalIDs = jobGroups{principals: nil}
)

// IDOf returns the stable ID of the enabled principal with this subject.
func (g jobGroups) IDOf(ctx context.Context, subject string) (string, error) {
	if g.principals == nil {
		return "", errNoPrincipalStore
	}

	p, err := g.principals.GetPrincipalBySubject(ctx, subject)
	if errors.Is(err, principal.ErrNotFound) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("get the principal of the approver: %w", err)
	}

	// Defense in depth: the principal store keys records by subject and
	// always sets an ID. This check stays so that a damaged or restored
	// record cannot give an empty or foreign ID to the job service.
	if p.ID == "" || p.Subject != subject {
		return "", fmt.Errorf("%w: inconsistent principal for approval", principal.ErrInvalid)
	}

	if !p.DisabledAt.IsZero() {
		return "", nil
	}

	return p.ID, nil
}

// MemberOfAny implements job.GroupReader. A principal that is disabled, or that
// no record names, is not a member of any group. Only an active membership
// counts: a suspended membership gives no rights, and the store ignores it.
// Any error of the store denies, also the refusal of too many group IDs.
func (g jobGroups) MemberOfAny(ctx context.Context, subject string, groupIDs []string) (bool, error) {
	id, err := g.IDOf(ctx, subject)
	if err != nil || id == "" {
		return false, err
	}

	member, err := g.principals.IsActiveMemberOfAny(ctx, id, groupIDs)
	if err != nil {
		return false, fmt.Errorf("check the active memberships of the approver: %w", err)
	}

	return member, nil
}

// GroupIDOf resolves a group owner at approval time. The exact key sorts
// first among keys at or above it. A longer name never grants access.
func (g jobGroups) GroupIDOf(ctx context.Context, name string) (string, error) {
	if g.principals == nil {
		return "", errNoPrincipalStore
	}

	if err := principal.ValidateGroupName(name); err != nil {
		return "", fmt.Errorf("owner group: %w", err)
	}

	key := strings.ToLower(name)
	rows, _, err := g.principals.ListGroups(ctx, principal.Query{
		Low: key, High: key + "\x01", After: "", Limit: 1, InstallationOnly: false,
	})
	if err != nil {
		return "", fmt.Errorf("read owner group: %w", err)
	}

	if len(rows) == 0 {
		return "", job.ErrNotFound
	}

	if len(rows) != 1 || !strings.EqualFold(rows[0].Name, key) || rows[0].ID == "" {
		return "", fmt.Errorf("%w: inconsistent owner group", principal.ErrInvalid)
	}

	return rows[0].ID, nil
}

// ApprovalTokenMadeBy compares the maker of the approving token with the
// job starter. Keep the token record in the server. The job needs only the
// answer for its audit entry.
func (g jobGroups) ApprovalTokenMadeBy(
	ctx context.Context, tokenID, principalID, starterID, starter string,
) (bool, error) {
	store, ok := g.principals.(interface {
		GetToken(ctx context.Context, id string) (accesstoken.Token, error)
	})
	if !ok {
		return false, errNoPrincipalStore
	}

	token, err := store.GetToken(ctx, tokenID)
	if err != nil {
		return false, fmt.Errorf("read the approving token: %w", err)
	}

	if token.ID != tokenID || token.PrincipalID != principalID {
		return false, fmt.Errorf("%w: inconsistent approval token", principal.ErrInvalid)
	}

	// Prefer stable IDs so that reusing a subject cannot transfer authorship.
	// A bootstrap administrator can have a subject but no principal record.
	switch {
	case token.MakerID != "" && starterID != "":
		return token.MakerID == starterID, nil
	case token.MakerID == "" && starterID == "" && token.CreatedBy != "" && starter != "":
		return token.CreatedBy == starter, nil
	default:
		return false, fmt.Errorf("%w: cannot compare the token maker and the starter", principal.ErrInvalid)
	}
}
