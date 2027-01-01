package errcode

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// PrincipalAlreadyExists means that a principal or a group with the same subject or name exists.
	PrincipalAlreadyExists = "principal.already-exists"
	// PrincipalBreakGlassKind means that the principal is marked as a break-glass account but is not a person.
	PrincipalBreakGlassKind = "principal.break-glass-kind"
	// PrincipalBreakGlassNoticeFailed means that the store could not write the break-glass notice.
	PrincipalBreakGlassNoticeFailed = "principal.break-glass-notice-failed"
	// PrincipalBreakGlassNoticeRefused means that the break-glass notice was refused.
	PrincipalBreakGlassNoticeRefused = "principal.break-glass-notice-refused"
	// PrincipalBreakGlassNoticeUnavailable means that the store cannot write the break-glass notice.
	PrincipalBreakGlassNoticeUnavailable = "principal.break-glass-notice-unavailable"
	// PrincipalBreakGlassPassword means that a break-glass account has a local password.
	PrincipalBreakGlassPassword = "principal.break-glass-password"
	// PrincipalDisabled means that the principal is disabled, so the request cannot change it.
	PrincipalDisabled = "principal.disabled"
	// PrincipalExternalAccount means that an access token is for an external service principal, whose account the
	// server cannot check in its source.
	PrincipalExternalAccount = "principal.external-token"
	// PrincipalHousekeeping means that a credential, a session, an access token or a trust rule names a housekeeping
	// principal, which acts only in the process of the server.
	PrincipalHousekeeping = "principal.housekeeping"
	// PrincipalInvalid means that the principal or the group is not valid.
	PrincipalInvalid = "principal.invalid"
	// PrincipalNoWorkingBreakGlass means that the change leaves too few working break-glass accounts.
	PrincipalNoWorkingBreakGlass = "principal.no-working-break-glass"
	// PrincipalManagedByDirectory means that a directory keeps the group, so the request cannot change it.
	PrincipalManagedByDirectory = "principal.managed-by-directory"
	// PrincipalNotDisabled means that the principal is not disabled, so the request cannot enable it.
	PrincipalNotDisabled = "principal.not-disabled"
	// PrincipalNotFound means that the principal, the group or the membership does not exist.
	PrincipalNotFound = "principal.not-found"
	// PrincipalRemovalAlertFailed means that the removal alert of a group claim sync could not be written; the sign-in
	// went on.
	PrincipalRemovalAlertFailed = "principal.removal-alert-failed"
	// PrincipalRemovalAlertMarkerInvalid means that the removal alert marker of a source was after the time of the
	// removal, so the server counted it as no marker.
	PrincipalRemovalAlertMarkerInvalid = "principal.removal-alert-marker-invalid"
	// PrincipalRemovalAlertUnrecorded means that the removal alert and the audit entry of its failure could not be
	// written, so the sign-in was refused.
	PrincipalRemovalAlertUnrecorded = "principal.removal-alert-unrecorded"
	// PrincipalReservedSubject means that the subject is one that the server reserves.
	PrincipalReservedSubject = "principal.reserved-subject"
	// PrincipalUnsupported means that the store of the server keeps no principals.
	PrincipalUnsupported = "principal.unsupported"
)

// principalSpecs are the codes of the principals and the groups.
func principalSpecs() []Spec {
	return []Spec{
		{
			Code:    PrincipalAlreadyExists,
			Meaning: "a principal or a group with the same subject or name exists",
			Args:    nil,
		},
		{
			Code:    PrincipalBreakGlassKind,
			Meaning: "the principal is marked as a break-glass account but is not a person",
			Args:    nil,
		},
		{
			Code:    PrincipalBreakGlassNoticeFailed,
			Meaning: "the store could not write the break-glass notice",
			Args:    nil,
		},
		{Code: PrincipalBreakGlassNoticeRefused, Meaning: "the break-glass notice was refused", Args: nil},
		{
			Code:    PrincipalBreakGlassNoticeUnavailable,
			Meaning: "the store cannot write the break-glass notice",
			Args:    nil,
		},
		{Code: PrincipalBreakGlassPassword, Meaning: "a break-glass account has a local password", Args: nil},
		{Code: PrincipalDisabled, Meaning: "the principal is disabled, so the request cannot change it", Args: nil},
		{
			Code: PrincipalExternalAccount,
			Meaning: "an access token is for an external service principal, whose account the server cannot check in its " +
				"source",
			Args: nil,
		},
		{Code: PrincipalInvalid, Meaning: "the principal or the group is not valid", Args: nil},
		noWorkingBreakGlassSpec(),
		{
			Code:    PrincipalManagedByDirectory,
			Meaning: "a directory keeps the group, so the request cannot change it",
			Args:    nil,
		},
		{
			Code:    PrincipalNotDisabled,
			Meaning: "the principal is not disabled, so the request cannot enable it",
			Args:    nil,
		},
		{Code: PrincipalNotFound, Meaning: "the principal, the group or the membership does not exist", Args: nil},
		{
			Code:    PrincipalRemovalAlertFailed,
			Meaning: "the removal alert of a group claim sync could not be written; the sign-in went on",
			Args:    nil,
		},
		{
			Code: PrincipalRemovalAlertMarkerInvalid,
			Meaning: "the removal alert marker of a source was after the time of the removal, so the server counted it " +
				"as no marker",
			Args: nil,
		},
		{
			Code:    PrincipalRemovalAlertUnrecorded,
			Meaning: "the removal alert and the audit entry of its failure could not be written, so the sign-in was refused",
			Args:    nil,
		},
		{
			Code:    PrincipalHousekeeping,
			Meaning: "a credential, a session, an access token or a trust rule names a housekeeping principal",
			Args:    nil,
		},
		{Code: PrincipalReservedSubject, Meaning: "the subject is one that the server reserves", Args: nil},
		{Code: PrincipalUnsupported, Meaning: "the store of the server keeps no principals", Args: nil},
	}
}

// noWorkingBreakGlassSpec is the code of a change that leaves too few
// working break-glass accounts.
func noWorkingBreakGlassSpec() Spec {
	return Spec{
		Code:    PrincipalNoWorkingBreakGlass,
		Meaning: "the change leaves too few working break-glass accounts",
		Args:    nil,
	}
}
