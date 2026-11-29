package backup

import (
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
)

// The actions of the audit entries that a restore writes for the second-factor
// rows that it does not keep.
const (
	// ActionDroppedTOTPAttempts is the action of the entry for the live TOTP
	// attempt rows of a factor that the restored data does not hold.
	ActionDroppedTOTPAttempts = "restore:drop-totp-attempts"
	// ActionClearedRecoveryCodes is the action of the entry for the live
	// recovery codes that a restore empties.
	ActionClearedRecoveryCodes = "restore:clear-recovery-codes"
	// ActionEndedTOTPLocks is the action of the entry for the live locks of a
	// TOTP factor that the restored data does not hold.
	ActionEndedTOTPLocks = "restore:end-totp-locks"
	// ActionCarriedTOTPDisable is the action of the entry for a restored TOTP
	// factor that the restore changes from enabled to disabled, because the
	// live factor of the same person is disabled.
	ActionCarriedTOTPDisable = "restore:carry-totp-disable"
	// ActionEndedTOTPDisable is the action of the entry for a live disabled
	// TOTP factor whose person has no factor in the restored data, so that the
	// disable ends with the factor.
	ActionEndedTOTPDisable = "restore:end-totp-disable"
)

// EndedTOTPDisable is one live disabled TOTP factor that the swap removed: the
// restored data holds no factor of the same person, so the disable ends with
// the factor.
type EndedTOTPDisable struct {
	// FactorID is the ID of the live factor.
	FactorID string
}

// Object returns the object text of the entry of e. It names the factor by its
// ID, and no person and no secret.
func (e EndedTOTPDisable) Object() string {
	return "restore ended the disable of TOTP factor " + e.FactorID
}

// Entry returns the audit entry of the swap that ended e, at the time at, in
// the scope @server. Its reason says why: the restored data holds no factor of
// the person, so the disable ends with the factor.
func (e EndedTOTPDisable) Entry(at time.Time) audit.Entry {
	return restoreEntry(at, ActionEndedTOTPDisable, e.Object(),
		"the restored data holds no factor of this person, so the disable ends with the factor")
}

// CarriedTOTPDisable is one restored TOTP factor that the swap changed from
// enabled to disabled: the live factor of the same person is disabled, and the
// restore never enables a factor again.
type CarriedTOTPDisable struct {
	// FactorID is the ID of the restored factor.
	FactorID string
}

// Object returns the object text of the entry of c. It names the factor by its
// ID, and no person and no secret.
func (c CarriedTOTPDisable) Object() string {
	return "restore disabled TOTP factor " + c.FactorID
}

// Entry returns the audit entry of the swap that carried c, at the time at, in
// the scope @server. Its reason says why: the live factor of the person is
// disabled, and the restored data holds the factor enabled.
func (c CarriedTOTPDisable) Entry(at time.Time) audit.Entry {
	return restoreEntry(at, ActionCarriedTOTPDisable, c.Object(),
		"the live factor of this person is disabled and the restored data holds the factor enabled, "+
			"so the restore keeps the disable")
}

// EndedTOTPLocks is what a swap ended: the live TOTP factors with a lock that
// still holds (the step-up lock or the sign-in lock) whose person has no factor
// in the restored data. The lock ends with the factor, and this is the only
// case where a restore ends a lock. A disable that ends this way has its own
// entry for each factor: see EndedTOTPDisable.
type EndedTOTPLocks struct {
	// Count is the count of the locked factors.
	Count int64
}

// Empty reports whether the swap ended no lock. An empty record writes no audit
// entry.
func (e EndedTOTPLocks) Empty() bool {
	return e.Count == 0
}

// Object returns the object text of the entry of e: the count of the locked
// factors. It names no person and no factor.
func (e EndedTOTPLocks) Object() string {
	return "restore ended the lock of " + countText(e.Count, "locked TOTP factor")
}

// Entry returns the audit entry of the swap that ended e, at the time at, in
// the scope @server. Its reason says why: the restored data does not hold the
// factor, so its lock ends with it.
func (e EndedTOTPLocks) Entry(at time.Time) audit.Entry {
	return restoreEntry(at, ActionEndedTOTPLocks, e.Object(),
		"the restored data does not hold the factor of this lock, so the lock ends with the factor")
}

// DroppedTOTPAttempts is what a swap dropped: the live reservations of a TOTP
// attempt whose factor the restored data does not hold. A reservation of a
// factor that is gone names no factor, so a later use must fail as unknown.
type DroppedTOTPAttempts struct {
	// Count is the count of the dropped rows.
	Count int64
}

// Empty reports whether the swap dropped no row. An empty record writes no
// audit entry.
func (d DroppedTOTPAttempts) Empty() bool {
	return d.Count == 0
}

// Object returns the object text of the entry of d: the count of the dropped
// rows. It names no person, no factor and no secret.
func (d DroppedTOTPAttempts) Object() string {
	return "restore dropped " + countText(d.Count, "TOTP attempt") + ": the restored data does not hold their factors"
}

// Entry returns the audit entry of the swap that dropped d, at the time at, in
// the scope @server. The server acts on its own here: the drop has no caller.
// Its reason says why: the restored data does not hold the factor of these
// attempts.
func (d DroppedTOTPAttempts) Entry(at time.Time) audit.Entry {
	return restoreEntry(at, ActionDroppedTOTPAttempts, d.Object(),
		"the restored data does not hold the factor of these attempts")
}

// ClearedRecoveryCodes is what a swap emptied: the live recovery codes. A
// backup carries no recovery code, so the codes of an older backup are not
// valid again, and each person makes new codes.
type ClearedRecoveryCodes struct {
	// Count is the count of the live codes that the swap removed.
	Count int64
}

// Empty reports whether the swap removed no code. An empty record writes no
// audit entry.
func (c ClearedRecoveryCodes) Empty() bool {
	return c.Count == 0
}

// Object returns the object text of the entry of c: the count of the removed
// codes. It names no person and no digest.
func (c ClearedRecoveryCodes) Object() string {
	return "restore removed " + countText(c.Count, "recovery code")
}

// Entry returns the audit entry of the swap that emptied c, at the time at, in
// the scope @server. Its reason says why: a restore never brings a recovery
// code back, and each person makes new codes.
func (c ClearedRecoveryCodes) Entry(at time.Time) audit.Entry {
	return restoreEntry(at, ActionClearedRecoveryCodes, c.Object(),
		"a backup carries no recovery code, so the codes of an older backup are not valid again")
}

// restoreEntry returns the audit entry of an automatic action of a restore in
// the scope @server.
func restoreEntry(at time.Time, action, object, reason string) audit.Entry {
	return audit.Entry{
		At:            at.UTC(),
		Namespace:     audit.ServerScope,
		Subject:       history.ServerSubject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        action,
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        reason,
		Origin:        nil,
	}
}
