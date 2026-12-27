package errcode

// The codes of the read and the redaction of a job log, and of the read of the
// proxy records of a job.
const (
	// JobLogNotAvailable means that the phase of the job has no log to read yet.
	JobLogNotAvailable = "job.log-not-available"
	// JobLogGone means that the content of the log is gone: its retention period
	// ended.
	JobLogGone = "job.log-gone"
	// JobLogMatchNotFound means that a match of a redaction is not in the log.
	JobLogMatchNotFound = "job.log-match-not-found"
	// JobLogOtherRedaction means that an earlier redaction replaced the log
	// version with another text than the request makes.
	JobLogOtherRedaction = "job.log-other-redaction"
	// JobRecordsReadStopped means that the server stopped a read of proxy records before the
	// page was complete.
	JobRecordsReadStopped = "job.records-read-stopped"
)

// jobLogSpecs are the codes of the read and the redaction of a job log, and of
// the read of the proxy records.
func jobLogSpecs() []Spec {
	return []Spec{
		{Code: JobLogNotAvailable, Meaning: "the phase of the job has no log to read yet", Args: nil},
		{Code: JobLogGone, Meaning: "the content of the log is gone, because its retention period ended", Args: nil},
		{
			Code:    JobLogMatchNotFound,
			Meaning: "a match of the redaction is not in the log, and the log did not change",
			Args:    []Arg{{Name: "unmatchedCount", Kind: KindQuantity}, {Name: "sentCount", Kind: KindQuantity}},
		},
		{
			Code:    JobLogOtherRedaction,
			Meaning: "an earlier redaction replaced the log version with another text",
			Args:    nil,
		},
		{
			Code:    JobRecordsReadStopped,
			Meaning: "the read of the proxy records reached its time limit, or the server stops",
			Args:    nil,
		},
	}
}
