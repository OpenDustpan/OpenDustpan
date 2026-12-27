package previewexemption

import (
	"context"
	"errors"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrUnavailable hides missing, inaccessible, conflicting and damaged rows
// and dependency failures. No returned value grants access.
var ErrUnavailable = errors.New("preview exemption unavailable")

// Access comes from a trusted management service. Check must recheck the
// caller and the exact operation under the namespace fence. It must not
// reenter the store. At is the service clock, never a request parameter.
type Access struct {
	Fence   namespace.Fence
	ActorID string
	At      time.Time
	Check   func(context.Context) error
}

// Grant identifies one immutable creation, even after revoke and reissue.
// Supply UTC record times at exact millisecond precision without a monotonic reading.
type Grant struct {
	ID     string
	Record Record
}

// Store manages protected records. List includes expired records for
// management and lapse processing. Only Exemption.Check evaluates a waiver.
// Create and Revoke atomically append one success entry. Revoke compares the
// entire snapshot. All refusals return ErrUnavailable and no result.
type Store interface {
	Create(ctx context.Context, access Access, record Record) (Grant, error)
	List(ctx context.Context, access Access, scope Scope) ([]Grant, error)
	Revoke(ctx context.Context, access Access, grant Grant) error
}

// WellFormed reports whether all the scope IDs are usable for a lookup.
func (s Scope) WellFormed() bool { return s.valid() }
