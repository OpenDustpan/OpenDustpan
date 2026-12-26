package errcode

// The codes of the read and the redaction of a job log.
const (
	// JobLogNotAvailable means that the phase of the job has no log to read yet.
	JobLogNotAvailable = "job.log-not-available"
	// JobLogMatchNotFound means that a match of a redaction is not in the log.
	JobLogMatchNotFound = "job.log-match-not-found"
	// JobLogOtherRedaction means that an earlier redaction replaced the log
	// version with another text than the request makes.
	JobLogOtherRedaction = "job.log-other-redaction"
)

// jobLogSpecs are the codes of the read and the redaction of a job log.
func jobLogSpecs() []Spec {
	return []Spec{
		{Code: JobLogNotAvailable, Meaning: "the phase of the job has no log to read yet", Args: nil},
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
	}
}
