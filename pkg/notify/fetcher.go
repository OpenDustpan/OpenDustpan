package notify

import "context"

// Fetcher reads one stored notification by its scope and ID.
// A delivery holds only the ID of its notification, and the dispatcher
// reads it through this port before each attempt.
type Fetcher interface {
	// Notification returns the stored notification of scope with the ID id.
	// It returns ErrNotFound for an absent notification or a notification
	// of another scope.
	Notification(ctx context.Context, scope Scope, id string) (Notification, error)
}
