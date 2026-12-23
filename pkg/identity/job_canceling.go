package identity

import "fmt"

// ErrJobCanceling reports a job token of a job that a user canceled, on a request
// that is not the last state write, the unlock or the encryption for that write. It
// wraps ErrDenied, so each adapter answers 403.
//
// Code rule: the job token of a canceled job can only write the last state, release the
// lock and encrypt values for its own stack while its apply step runs, whatever grants the
// person who started the job holds.
var ErrJobCanceling = fmt.Errorf("%w: the job is canceling", ErrDenied)
