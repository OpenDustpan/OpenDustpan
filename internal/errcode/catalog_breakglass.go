package errcode

const (
	// BreakGlassLimitUnavailable means that the server could not read a valid
	// limit of a break-glass session, so it started no session.
	BreakGlassLimitUnavailable = "break-glass.limit-unavailable"
	// BreakGlassRequestUnrecorded means that the server could not write the
	// audit entry of a request of a break-glass session, so it did no work.
	BreakGlassRequestUnrecorded = "break-glass.request-unrecorded"
	// BreakGlassSelfReview means that a person of a break-glass use tried to record the verdict of its review.
	BreakGlassSelfReview = "break-glass.self-review"
	// BreakGlassNotFound means that no break-glass account has the ID, or that
	// the passkey does not belong to the account.
	BreakGlassNotFound = "break-glass.not-found"
	// BreakGlassNoToken means that a break-glass account asked for an access
	// token. The account acts only through its console session.
	BreakGlassNoToken = "break-glass.no-access-token"
)

// breakGlassSpecs are the codes of the reviews of the break-glass uses and of
// the break-glass accounts.
func breakGlassSpecs() []Spec {
	return []Spec{
		{
			Code:    BreakGlassLimitUnavailable,
			Meaning: "the server could not read a valid limit of a break-glass session and started no session",
			Args:    nil,
		},
		{
			Code:    BreakGlassRequestUnrecorded,
			Meaning: "the server could not write the audit entry of a request of a break-glass session and did no work",
			Args:    nil,
		},
		{
			Code:    BreakGlassSelfReview,
			Meaning: "a person of the break-glass use cannot record the verdict of its review",
			Args:    nil,
		},
		{
			Code:    BreakGlassNotFound,
			Meaning: "no break-glass account has the ID, or the passkey does not belong to the account",
			Args:    nil,
		},
		{
			Code:    BreakGlassNoToken,
			Meaning: "a break-glass account gets no access token and acts only through its console session",
			Args:    nil,
		},
	}
}
