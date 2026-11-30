package registry

// ClaimArchiveForTest runs claimArchive, for the external tests that prove the
// name check and the platform check of a release each alone. The name rule of a
// plugin archive follows from its platform, so a release that Validate accepts
// up to this point cannot repeat only one of the two.
func ClaimArchiveForTest(seenName, seenPlatform map[string]bool, a Archive) error {
	return claimArchive(seenName, seenPlatform, a)
}
