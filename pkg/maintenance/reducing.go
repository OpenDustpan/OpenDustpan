package maintenance

// Kinds returns the journal kinds that a replay accepts, a copy each time.
func Kinds() []string {
	return []string{
		RevokedSession, RevokedToken, RevokedPrincipal, RevokedTempAdmin, RevokedGrant, RevokedJoinToken,
		RevokedProvider, RevokedRunner,
	}
}
