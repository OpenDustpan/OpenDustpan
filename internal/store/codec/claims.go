package codec

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/workspace"
)

// ErrClaimRow reports a claim row that the store cannot read: a row of
// another version of the schema, or a damaged row. A caller fails closed.
var ErrClaimRow = errors.New("claim row is not readable")

// ClaimAddressesText returns the stored text of an address set: a JSON
// array of strings.
func ClaimAddressesText(addresses []string) (string, error) {
	raw, err := json.Marshal(addresses)
	if err != nil {
		return "", fmt.Errorf("encode claim addresses: %w", err)
	}

	return string(raw), nil
}

// ParseClaimAddresses reads the stored text of an address set. A value that
// is not a JSON array of strings is an error, so a damaged row never reads
// as an empty set.
func ParseClaimAddresses(text string) ([]string, error) {
	var out []string

	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return nil, fmt.Errorf("%w: addresses: %w", ErrClaimRow, err)
	}

	// Defense in depth: checkClaimSet also refuses an empty set. This check
	// stays so that the text "null" is refused where it is read, for each
	// caller of this function, and it does not rely on the set check.
	if out == nil {
		return nil, fmt.Errorf("%w: addresses are null", ErrClaimRow)
	}

	return out, nil
}

// ClaimRow holds the columns of one claim row.
type ClaimRow struct {
	ID          string
	WorkspaceID string
	Base        string
	Addresses   string
	Principal   string
	JobID       string
	TriggerName string
	State       string
	StartedAtMs int64
	EndedAtMs   int64
	// LeaseEndsAtMs is the end of the lease, or 0 for a claim of a job.
	LeaseEndsAtMs int64
	// RenewedAtMs is the time of the last renewal, or 0 for a claim that no
	// one renewed.
	RenewedAtMs int64
	// BlockerID is the blocking claim of a refused claim, or empty.
	BlockerID string
	// OverlapAddress is the shared address of a refused claim, or empty.
	OverlapAddress string
	// LastClientSerial is the client serial of the last committed upload under
	// the claim, or -1 when the claim has none.
	LastClientSerial int64
	// StrictCase is the strict case of the claim, or empty.
	StrictCase string
	// RefusalCase is the strict case that refused a claim, or empty.
	RefusalCase string
	// PlanID is the stored plan of the claim of a job, or empty.
	PlanID string
	// NoState is set when the plan of the claim found no state.
	NoState bool
}

// noSerial is the stored form of a serial that does not exist. A state serial
// is never negative.
const noSerial int64 = -1

// SerialFromRow reads a stored serial: nil for noSerial, or ErrClaimRow for any
// other negative value.
func SerialFromRow(v int64) (*int64, error) {
	var none *int64

	switch {
	case v == noSerial:
		return none, nil
	case v < noSerial:
		return none, fmt.Errorf("%w: serial %d", ErrClaimRow, v)
	default:
		return &v, nil
	}
}

// ClaimSerialRow holds the serials that the finalize of a merge reads in its
// transaction.
type ClaimSerialRow struct {
	ClaimID string
	// Client is the serial that the pending version was declared with.
	Client int64
	// Last is the last client serial of the claim, or -1 for none.
	Last int64
	// Base is the serial of the base of the claim, or -1 for no base.
	Base int64
	// Force reports a forced version, which skips the check.
	Force bool
}

// Check runs the client serial check of the workspace package on the row. It
// is the check of the commit transaction.
//
// Defense in depth: the service checks the client serial at the declare and
// before the merge. This check does not rely on them. It stays so that two
// uploads of one claim that both passed those checks cannot both commit.
func (r ClaimSerialRow) Check() error {
	if r.Force {
		return nil
	}

	last, err := SerialFromRow(r.Last)
	if err != nil {
		return err
	}

	base, err := SerialFromRow(r.Base)
	if err != nil {
		return err
	}

	return workspace.CheckClientSerial(r.ClaimID, r.Client, last, base)
}

// AfterDirectWrite returns the last client serial of a strict claim after a
// write of its job that does not merge under the claim. Client is the serial of
// that write. A write never lowers the last client serial, except a forced one,
// as a forced upload under the claim does.
func (r ClaimSerialRow) AfterDirectWrite() int64 {
	if r.Force {
		return r.Client
	}

	return max(r.Last, r.Client)
}

// LeaseMillis returns the stored form of the end of a lease: Unix
// milliseconds, or 0 for no lease.
func LeaseMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}

	return Millis(t)
}

// ClaimFromRow reads a claim from its row. An unknown state or a damaged
// address text is ErrClaimRow.
func ClaimFromRow(r ClaimRow) (workspace.Claim, error) {
	addresses, err := ParseClaimAddresses(r.Addresses)
	if err != nil {
		return workspace.Claim{}, err
	}

	if setErr := checkClaimSet(addresses, workspace.StrictCase(r.StrictCase)); setErr != nil {
		return workspace.Claim{}, setErr
	}

	state, err := checkClaimState(&r)
	if err != nil {
		return workspace.Claim{}, err
	}

	if fieldsErr := checkClaimFields(&r); fieldsErr != nil {
		return workspace.Claim{}, fieldsErr
	}

	lastSerial, err := SerialFromRow(r.LastClientSerial)
	if err != nil {
		return workspace.Claim{}, err
	}

	var ended, lease, renewed time.Time
	if r.EndedAtMs != 0 {
		ended = FromMillis(r.EndedAtMs)
	}

	if r.LeaseEndsAtMs != 0 {
		lease = FromMillis(r.LeaseEndsAtMs)
	}

	if r.RenewedAtMs != 0 {
		renewed = FromMillis(r.RenewedAtMs)
	}

	claim := workspace.Claim{
		ID:          r.ID,
		WorkspaceID: workspace.ID(r.WorkspaceID),
		Base:        workspace.StateVersionID(r.Base),
		NoState:     r.NoState,
		Addresses:   addresses,
		Principal:   r.Principal,
		JobID:       r.JobID,
		Trigger:     r.TriggerName,
		State:       state,
		StartedAt:   FromMillis(r.StartedAtMs),
		EndedAt:     ended,
		LeaseEndsAt: lease,
		RenewedAt:   renewed,

		BlockerID:        r.BlockerID,
		OverlapAddress:   r.OverlapAddress,
		LastClientSerial: lastSerial,
		StrictCase:       workspace.StrictCase(r.StrictCase),
		RefusalCase:      workspace.StrictCase(r.RefusalCase),
		PlanID:           r.PlanID,
	}

	if !workspace.ValidClaimBase(&claim) {
		return workspace.Claim{}, fmt.Errorf("%w: the base of the claim is not explicit", ErrClaimRow)
	}

	// A claim of a job that names no plan and takes no turns never reads as a
	// claim that is compared by its addresses.
	if !workspace.ValidClaimPlan(&claim) {
		return workspace.Claim{}, fmt.Errorf("%w: the plan of the claim does not agree with its job", ErrClaimRow)
	}

	return claim, nil
}

// checkClaimSet checks that the stored address set of a claim is what the
// registry stores: not empty, within the bounds, with no empty address, and
// trimmed, sorted and without duplicates. A claim of the whole workspace is the
// only one with an empty set, and it has no other. A row that is not is
// ErrClaimRow.
func checkClaimSet(addresses []string, strict workspace.StrictCase) error {
	whole := strict == workspace.StrictWholeWorkspace

	switch {
	case whole && len(addresses) != 0:
		return fmt.Errorf("%w: a claim of the whole workspace names an address", ErrClaimRow)
	case whole:
		return nil
	case len(addresses) == 0:
		return fmt.Errorf("%w: the address set is empty", ErrClaimRow)
	case len(addresses) > workspace.MaxClaimAddresses:
		return fmt.Errorf("%w: the address set holds %d addresses", ErrClaimRow, len(addresses))
	}

	// Defense in depth: the normalized-set check below also refuses an empty
	// address. This check stays so that an empty address is refused by its own
	// rule, and it does not rely on that check.
	for _, a := range addresses {
		if a == "" || len(a) > workspace.MaxClaimAddressLength {
			return fmt.Errorf("%w: an address is empty or too long", ErrClaimRow)
		}
	}

	if !slices.Equal(addresses, workspace.NormalizeClaimAddresses(addresses)) {
		return fmt.Errorf("%w: the address set is not normalized", ErrClaimRow)
	}

	return nil
}

// leaseDamaged reports a row whose lease does not fit its job: a claim of a job
// has no lease, a claim with no job has one, and only a claim with a lease has
// a renewal time.
func leaseDamaged(r *ClaimRow) bool {
	return (r.JobID == "") == (r.LeaseEndsAtMs == 0) || (r.RenewedAtMs != 0 && r.LeaseEndsAtMs == 0)
}

// checkClaimState checks that the state of a row is known and agrees with its
// end time. It returns the state.
func checkClaimState(r *ClaimRow) (workspace.ClaimState, error) {
	state := workspace.ClaimState(r.State)

	switch {
	case state != workspace.ClaimAccepted && state != workspace.ClaimEnded && state != workspace.ClaimRefused:
		return "", fmt.Errorf("%w: unknown state %q", ErrClaimRow, r.State)
	case state == workspace.ClaimAccepted && r.EndedAtMs != 0:
		return "", fmt.Errorf("%w: an accepted claim has an end time", ErrClaimRow)
	case state == workspace.ClaimEnded && r.EndedAtMs == 0:
		return "", fmt.Errorf("%w: an ended claim has no end time", ErrClaimRow)
	default:
		return state, checkClaimBlocker(state, r)
	}
}

// checkClaimBlocker checks that only a refused claim has a blocker, and that a
// refused claim has a job, a blocker, exactly one of an address and a strict
// case, and no lease or end time.
func checkClaimBlocker(state workspace.ClaimState, r *ClaimRow) error {
	hasBlocker := r.BlockerID != "" || r.OverlapAddress != "" || r.RefusalCase != ""

	switch {
	case state != workspace.ClaimRefused && hasBlocker:
		return fmt.Errorf("%w: only a refused claim has a blocker", ErrClaimRow)
	case state == workspace.ClaimRefused && (r.EndedAtMs != 0 || r.LeaseEndsAtMs != 0 || r.JobID == "" ||
		r.BlockerID == "" || (r.OverlapAddress == "") == (r.RefusalCase == "")):
		return fmt.Errorf(
			"%w: a refused claim has a job, a blocker, an address or a strict case, and no lease or end time",
			ErrClaimRow,
		)
	default:
		return nil
	}
}

// checkClaimFields checks that the lease of a row agrees with its job, that its
// strict cases are known, and that the fields that a claim always has are not
// empty. An unknown case never reads as no case: the claim would then stop
// taking turns.
func checkClaimFields(r *ClaimRow) error {
	switch {
	case !workspace.StrictCase(r.StrictCase).Valid() || !workspace.StrictCase(r.RefusalCase).Valid():
		return fmt.Errorf("%w: unknown strict case", ErrClaimRow)
	case leaseDamaged(r):
		return fmt.Errorf("%w: the lease of the claim does not agree with its job", ErrClaimRow)
	case r.JobID == "" && r.LastClientSerial != noSerial:
		return fmt.Errorf("%w: a claim with no job has a client serial", ErrClaimRow)
	case r.ID == "" || r.WorkspaceID == "" || r.Principal == "":
		return fmt.Errorf("%w: a claim has an empty ID, workspace or principal", ErrClaimRow)
	default:
		return nil
	}
}
