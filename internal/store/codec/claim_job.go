package codec

// SameJob reports whether a claim and a state version have the same job.
//
// Defense in depth: the check of the schema gives each strict claim a job. The
// check of the empty job does not rely on it; it stays so that a claim with no
// job never lets a version with no job pass.
func SameJob(claimJob, originJob string) bool {
	return claimJob != "" && claimJob == originJob
}
