package trigger

import "fmt"

// LimitError identifies which save limit the new row would exceed. The
// response contains only the effective limit and never a stored row.
type LimitError struct {
	Followers bool
	Limit     int
}

func (r *LimitError) Error() string {
	if r.Followers {
		return fmt.Sprintf(
			"the follower limit for this source is %d: remove a follower or ask an administrator to raise the limit",
			r.Limit,
		)
	}
	return fmt.Sprintf(
		"the trigger limit for this unit is %d: remove a trigger or ask an administrator to raise the limit",
		r.Limit,
	)
}

// Unwrap identifies a limit refusal as an invalid save.
func (r *LimitError) Unwrap() error { return ErrInvalid }
