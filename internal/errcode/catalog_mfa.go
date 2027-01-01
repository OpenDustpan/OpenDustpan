package errcode

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// MFACeremonyFailed means that the response of the authenticator failed a check of the passkey protocol.
	MFACeremonyFailed = "mfa.ceremony-failed"
	// MFACeremonyNotOpen means that no open passkey ceremony has the challenge of the response.
	MFACeremonyNotOpen = "mfa.ceremony-not-open"
	// MFACeremonyWrongPerson means that the passkey ceremony belongs to another person or session.
	MFACeremonyWrongPerson = "mfa.ceremony-wrong-person"
	// MFABreakGlassReasonRequired means that the sign-in of a break-glass account needs a reason that the person types.
	MFABreakGlassReasonRequired = "mfa.break-glass-reason-required"
	// MFAEnrollmentCodeInvalid means that the request for an enrollment code has no valid reason or names no person.
	MFAEnrollmentCodeInvalid = "mfa.enrollment-code-invalid"
	// MFAEnrollmentCodeNotFound means that the person has no open enrollment code with this ID.
	MFAEnrollmentCodeNotFound = "mfa.enrollment-code-not-found"
	// MFAFactorInvalid means that the request for a TOTP factor has a body that is not valid.
	MFAFactorInvalid = "mfa.factor-invalid"
	// MFAFactorNotFound means that the caller holds no second factor with this ID.
	MFAFactorNotFound = "mfa.factor-not-found"
	// MFAFreshStepRequired means that the write needs a fresh authentication step.
	MFAFreshStepRequired = "mfa.fresh-step-required"
	// MFAKeyExists means that a person already holds the passkey of the authenticator.
	MFAKeyExists = "mfa.passkey-exists"
	// MFAKeyInvalid means that a value of the passkey request is not valid.
	MFAKeyInvalid = "mfa.passkey-invalid"
	// MFAKeyLimit means that the person holds the most passkeys that one person can hold.
	MFAKeyLimit = "mfa.passkey-limit"
	// MFAKeyNotFound means that the person has no passkey with this ID.
	MFAKeyNotFound = "mfa.passkey-not-found"
	// MFAKeySuspended means that a counter that went back suspended the passkey.
	MFAKeySuspended = "mfa.passkey-suspended"
	// MFAOff means that the change needs built-in MFA, and the setting mfa.enabled is off.
	MFAOff = "mfa.off"
	// MFARateLimited means that the person started too many passkey ceremonies in a short time.
	MFARateLimited = "mfa.rate-limited"
	// MFASecondFactorFailed means that the second factor or the enrollment code is not valid.
	MFASecondFactorFailed = "mfa.second-factor-failed"
	// MFASessionRequired means that the passkey route needs the console session of a person.
	MFASessionRequired = "mfa.session-required"
	// MFASignInBusy means that the server found no place for the check of the passkey in time.
	MFASignInBusy = "mfa.sign-in-busy"
	// MFASignInFailed means that the passkey sign-in failed and the person starts it again.
	MFASignInFailed = "mfa.sign-in-failed"
	// MFAUnavailable means that the passkey store cannot answer.
	MFAUnavailable = "mfa.unavailable"
)

// mfaSpecs are the codes of the factors of a person.
func mfaSpecs() []Spec {
	return append(mfaCeremonySpecs(), mfaFactorSpecs()...)
}

// mfaCeremonySpecs are the codes of the ceremonies and enrollment codes of a person.
func mfaCeremonySpecs() []Spec {
	return []Spec{
		{
			Code:    MFACeremonyFailed,
			Meaning: "the response of the authenticator failed a check of the passkey protocol",
			Args:    nil,
		},
		{
			Code:    MFACeremonyNotOpen,
			Meaning: "no open passkey ceremony has the challenge of the response",
			Args:    nil,
		},
		{
			Code:    MFACeremonyWrongPerson,
			Meaning: "the passkey ceremony belongs to another person or session",
			Args:    nil,
		},
		{
			Code:    MFABreakGlassReasonRequired,
			Meaning: "the sign-in of a break-glass account needs a reason that the person types",
			Args:    nil,
		},
		{
			Code:    MFAEnrollmentCodeInvalid,
			Meaning: "the request for an enrollment code has no valid reason or names no person",
			Args:    nil,
		},
		{
			Code:    MFAEnrollmentCodeNotFound,
			Meaning: "the person has no open enrollment code with this ID",
			Args:    nil,
		},
	}
}

// mfaFactorSpecs are the codes of the factors and the sign-in of a person.
func mfaFactorSpecs() []Spec {
	return []Spec{
		{Code: MFAFactorInvalid, Meaning: "the request for a TOTP factor has a body that is not valid", Args: nil},
		{Code: MFAFactorNotFound, Meaning: "the caller holds no second factor with this ID", Args: nil},
		{Code: MFAFreshStepRequired, Meaning: "the write needs a fresh authentication step", Args: nil},
		{
			Code:    MFAKeyExists,
			Meaning: "a person already holds the passkey of the authenticator",
			Args:    nil,
		},
		{Code: MFAKeyInvalid, Meaning: "a value of the passkey request is not valid", Args: nil},
		{
			Code:    MFAKeyLimit,
			Meaning: "the person holds the most passkeys that one person can hold",
			Args:    []Arg{{Name: argLimit, Kind: KindQuantity}},
		},
		{Code: MFAKeyNotFound, Meaning: "the person has no passkey with this ID", Args: nil},
		{
			Code:    MFAKeySuspended,
			Meaning: "a counter that went back suspended the passkey",
			Args:    nil,
		},
		{Code: MFAOff, Meaning: "the change needs built-in MFA, and the setting mfa.enabled is off", Args: nil},
		{
			Code:    MFARateLimited,
			Meaning: "the person started too many passkey ceremonies in a short time",
			Args:    nil,
		},
		{
			Code:    MFASecondFactorFailed,
			Meaning: "the second factor or the enrollment code is not valid",
			Args:    nil,
		},
		{
			Code:    MFASessionRequired,
			Meaning: "the passkey route needs the console session of a person",
			Args:    nil,
		},
		{
			Code:    MFASignInBusy,
			Meaning: "the server found no place for the check of the passkey in time, and the client sends the same response again",
			Args:    nil,
		},
		{
			Code:    MFASignInFailed,
			Meaning: "the passkey sign-in failed and the person starts it again",
			Args:    nil,
		},
		{Code: MFAUnavailable, Meaning: "the passkey store cannot answer", Args: nil},
	}
}
