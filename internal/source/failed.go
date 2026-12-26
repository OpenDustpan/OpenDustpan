package source

// FailedError is an ErrFetchFailed with a text for the people who read the job. Its
// cause can name an address of the server or hold the text of a database, so only
// the log and the record of the operation have it.
type FailedError struct {
	text  string
	cause error
}

// Failed returns an ErrFetchFailed that shows text to the job. text never comes from
// an error that the caller did not check.
func Failed(text string, cause error) *FailedError {
	return &FailedError{text: text, cause: cause}
}

// Text returns the text for the job.
func (e *FailedError) Text() string { return e.text }

// Error implements error. It has the cause.
func (e *FailedError) Error() string {
	return ErrFetchFailed.Error() + ": " + e.cause.Error()
}

// Unwrap returns ErrFetchFailed and the cause.
func (e *FailedError) Unwrap() []error { return []error{ErrFetchFailed, e.cause} }
