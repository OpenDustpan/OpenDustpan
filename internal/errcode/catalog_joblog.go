package errcode

// JobLogNotAvailable means that the phase of the job has no log to read yet.
const JobLogNotAvailable = "job.log-not-available"

// JobLogGone means that the content of the log is gone: its retention period
// ended.
const JobLogGone = "job.log-gone"

// JobRecordsReadStopped means that the server stopped a read of proxy records before the
// page was complete.
const JobRecordsReadStopped = "job.records-read-stopped"

// jobLogSpecs are the codes of the read of a job log.
func jobLogSpecs() []Spec {
	return []Spec{
		{Code: JobLogNotAvailable, Meaning: "the phase of the job has no log to read yet", Args: nil},
		{Code: JobLogGone, Meaning: "the content of the log is gone, because its retention period ended", Args: nil},
		{
			Code:    JobRecordsReadStopped,
			Meaning: "the read of the proxy records reached its time limit, or the server stops",
			Args:    nil,
		},
	}
}
