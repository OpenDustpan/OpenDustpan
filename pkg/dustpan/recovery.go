package dustpan

import "opendustpan.org/opendustpan/pkg/job"

// JobRecoveryStore is the optional persistence port of the recovery files of
// jobs and of their retention. A job store passed to WithJobStore can
// implement it. A store that does not implement it serves no recovery file
// route and deletes no recovery file in the artifact sweep.
type JobRecoveryStore interface {
	job.UnstoredStates
	job.UnstoredRetention
}
