package errcode

// JobLogNotAvailable means that the phase of the job has no log to read yet.
const JobLogNotAvailable = "job.log-not-available"

// JobLogGone means that the content of the log is gone: its retention period
// ended.
const JobLogGone = "job.log-gone"

// jobLogSpecs are the codes of the read of a job log.
func jobLogSpecs() []Spec {
	return []Spec{
		{Code: JobLogNotAvailable, Meaning: "the phase of the job has no log to read yet", Args: nil},
		{Code: JobLogGone, Meaning: "the content of the log is gone, because its retention period ended", Args: nil},
	}
}
