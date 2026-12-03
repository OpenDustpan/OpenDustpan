package registry

// ValidateKindForTest runs the kind dispatch of Release.Validate for a release of
// kind, for the external test that proves the default branch alone.
// Address.Validate refuses an unknown kind first, so Validate never reaches it.
func ValidateKindForTest(kind Kind) error {
	var r Release

	r.Address.Kind = kind

	return r.validateKind()
}

// ClaimArchiveForTest runs claimArchive, for the external tests that prove the
// name check and the platform check of a release each alone. The name rule of a
// plugin archive follows from its platform, so a release that Validate accepts
// up to this point cannot repeat only one of the two.
func ClaimArchiveForTest(seenName, seenPlatform map[string]bool, a Archive) error {
	return claimArchive(seenName, seenPlatform, a)
}

// PluginClaimSeedForTest returns the seed of the names that validatePlugin gives
// to claimArchive, for the external test that proves the seed alone. The
// exact-name rule of validatePluginArchive refuses the same names first, so
// Validate never reaches the seed with such a name.
func PluginClaimSeedForTest(r Release) map[string]bool {
	return pluginClaimSeed(r)
}
