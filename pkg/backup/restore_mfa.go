package backup

import (
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
)

// The actions of the audit entries that a restore that replaces access writes
// for the second factors. The server acts on its own here: the steps have no
// caller. Each entry names counts and IDs, never a secret, a digest or a code.
const (
	// ActionCarriedTOTPLocks is the action of the entry of the restored TOTP
	// factors that got the stricter live lock state of their person.
	ActionCarriedTOTPLocks = "restore:carry-totp-locks"
	// ActionEndedTOTPLocks is the action of the entry of the live TOTP
	// factors with a lock or a disable whose person has no factor in the
	// restored data.
	ActionEndedTOTPLocks = "restore:end-totp-locks"
	// ActionDroppedTOTPAttempts is the action of the entry of the live TOTP
	// attempts of a person who has no factor in the restored data.
	ActionDroppedTOTPAttempts = "restore:drop-totp-attempts"
	// ActionClearedRecoveryCodes is the action of the entry of the live
	// recovery codes that a restore that replaces access removes.
	ActionClearedRecoveryCodes = "restore:clear-recovery-codes"
	// ActionCarriedTOTPDisable is the action of the entry of one restored
	// TOTP factor that the restored data holds enabled while the live data
	// holds the person disabled. The restore keeps the disable.
	ActionCarriedTOTPDisable = "restore:carry-totp-disable"
	// ActionEndedTOTPDisable is the action of the entry of one live disabled
	// TOTP factor whose person has no factor in the restored data.
	ActionEndedTOTPDisable = "restore:end-totp-disable"
)

// The reasons of the audit entries of the second factors.
const (
	reasonNoFactor     = "the restored data does not hold the factor of the person"
	reasonOlderLock    = "the restored data holds an older lock state of the person"
	reasonEnabledThere = "the restored data holds the factor of the person enabled"
	reasonCodesCleared = "a backup does not hold recovery codes, so that a used code does not become valid again"
)

// CarriedTOTPLocks is the count of the restored TOTP factors whose lock state
// the restore raised to the stricter live state of the same person.
type CarriedTOTPLocks struct {
	Factors int64
}

// Empty reports whether the restore raised no factor. An empty record writes
// no audit entry.
func (c CarriedTOTPLocks) Empty() bool { return c.Factors == 0 }

// Entry returns the audit entry of c at the time at.
func (c CarriedTOTPLocks) Entry(at time.Time) audit.Entry {
	return mfaRestoreEntry(at, ActionCarriedTOTPLocks, c.Object(), reasonOlderLock)
}

// Object returns the object text of the entry of c.
func (c CarriedTOTPLocks) Object() string {
	return "restore kept the live lock state in " + countText(c.Factors, "restored TOTP factor")
}

// EndedTOTPLocks is the count of the live TOTP factors with a lock or a
// disable that a restore that replaces access removed, because the restored
// data holds no factor of the person.
type EndedTOTPLocks struct {
	Factors int64
}

// Empty reports whether the restore ended no lock. An empty record writes no
// audit entry.
func (e EndedTOTPLocks) Empty() bool { return e.Factors == 0 }

// Entry returns the audit entry of e at the time at.
func (e EndedTOTPLocks) Entry(at time.Time) audit.Entry {
	return mfaRestoreEntry(at, ActionEndedTOTPLocks, e.Object(), reasonNoFactor)
}

// Object returns the object text of the entry of e.
func (e EndedTOTPLocks) Object() string {
	return "restore ended the lock of " + countText(e.Factors, "locked TOTP factor")
}

// DroppedTOTPAttempts is the count of the live TOTP attempts that a restore
// that replaces access deleted, because the restored data holds no factor of
// the person.
type DroppedTOTPAttempts struct {
	Attempts int64
}

// Empty reports whether the restore deleted no attempt. An empty record
// writes no audit entry.
func (d DroppedTOTPAttempts) Empty() bool { return d.Attempts == 0 }

// Entry returns the audit entry of d at the time at.
func (d DroppedTOTPAttempts) Entry(at time.Time) audit.Entry {
	return mfaRestoreEntry(at, ActionDroppedTOTPAttempts, d.Object(), reasonNoFactor)
}

// Object returns the object text of the entry of d.
func (d DroppedTOTPAttempts) Object() string {
	return "restore deleted " + countText(d.Attempts, "TOTP attempt")
}

// ClearedRecoveryCodes is the count of the live recovery codes that a
// restore that replaces access removed.
type ClearedRecoveryCodes struct {
	Codes int64
}

// Empty reports whether the restore removed no code. An empty record writes
// no audit entry, because no action took place.
func (c ClearedRecoveryCodes) Empty() bool { return c.Codes == 0 }

// Entry returns the audit entry of c at the time at.
func (c ClearedRecoveryCodes) Entry(at time.Time) audit.Entry {
	return mfaRestoreEntry(at, ActionClearedRecoveryCodes, c.Object(), reasonCodesCleared)
}

// Object returns the object text of the entry of c. It names the count only.
func (c ClearedRecoveryCodes) Object() string {
	return "restore removed " + countText(c.Codes, "recovery code") + ": each person must make new codes"
}

// CarriedTOTPDisable is one restored TOTP factor that the restored data holds
// enabled while the live data holds a disabled factor of the same person.
// The restore keeps the disable, and writes one entry for each such factor.
type CarriedTOTPDisable struct {
	FactorID string
	PersonID string
}

// Entry returns the audit entry of c at the time at.
func (c CarriedTOTPDisable) Entry(at time.Time) audit.Entry {
	return mfaRestoreEntry(at, ActionCarriedTOTPDisable,
		"restore kept the disable of TOTP factor "+c.FactorID+" of principal "+c.PersonID, reasonEnabledThere)
}

// EndedTOTPDisable is one live disabled TOTP factor that a restore that
// replaces access removed, because the restored data holds no factor of the
// person. The restore writes one entry for each such factor.
type EndedTOTPDisable struct {
	FactorID string
	PersonID string
}

// Entry returns the audit entry of e at the time at.
func (e EndedTOTPDisable) Entry(at time.Time) audit.Entry {
	return mfaRestoreEntry(at, ActionEndedTOTPDisable,
		"restore ended the disable of TOTP factor "+e.FactorID+" of principal "+e.PersonID, reasonNoFactor)
}

// MFARestore is the record of the second-factor steps of one restore that
// replaces access, for its audit entries.
type MFARestore struct {
	Carried         CarriedTOTPLocks
	Ended           EndedTOTPLocks
	Dropped         DroppedTOTPAttempts
	Cleared         ClearedRecoveryCodes
	CarriedDisables []CarriedTOTPDisable
	EndedDisables   []EndedTOTPDisable
}

// Empty reports whether m writes no audit entry.
func (m MFARestore) Empty() bool {
	return m.Carried.Empty() && m.Ended.Empty() && m.Dropped.Empty() && m.Cleared.Empty() &&
		len(m.CarriedDisables) == 0 && len(m.EndedDisables) == 0
}

// Entries returns the audit entries of m at the time at, in a fixed order.
// An empty record of a count writes no entry. Each disable writes its own
// entry, with no exception.
func (m MFARestore) Entries(at time.Time) []audit.Entry {
	var out []audit.Entry

	if !m.Carried.Empty() {
		out = append(out, m.Carried.Entry(at))
	}

	for _, d := range m.CarriedDisables {
		out = append(out, d.Entry(at))
	}

	if !m.Ended.Empty() {
		out = append(out, m.Ended.Entry(at))
	}

	for _, d := range m.EndedDisables {
		out = append(out, d.Entry(at))
	}

	if !m.Dropped.Empty() {
		out = append(out, m.Dropped.Entry(at))
	}

	if !m.Cleared.Empty() {
		out = append(out, m.Cleared.Entry(at))
	}

	return out
}

// mfaRestoreEntry returns one audit entry of the scope @server at the time at,
// with the subject of the server.
func mfaRestoreEntry(at time.Time, action, object, reason string) audit.Entry {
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
