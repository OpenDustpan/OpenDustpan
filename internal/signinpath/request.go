package signinpath

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/pkg/session"
)

// RequestSealer binds a redirect callback to the version that authenticated
// the request. The session write checks that version again after the exchange.
type RequestSealer interface {
	SealRequest(ctx context.Context, claims session.RequestClaims) (string, error)
	OpenBoundRequest(ctx context.Context, raw string, now time.Time) (session.RequestClaims, string, error)
}

type requestKey struct{}

// WithRequestKey carries the authenticated version through the callback.
func WithRequestKey(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestKey{}, id)
}

// CheckRequestKey runs under the same lock as the restore swap and session
// insertion. Other sign-in methods have no redirect.
//
// Defense in depth: OpenBoundRequest checks durable membership before the
// provider exchange. This transaction cannot rely on that check. A restore
// can remove the version or an administrator can retire it during exchange.
// An ordinary rotation leaves it open.
func CheckRequestKey(ctx context.Context, retiredAt func(context.Context, string) (time.Time, bool, error)) error {
	id, bound := ctx.Value(requestKey{}).(string)
	if !bound {
		return nil
	}

	if session.ValidKeyID(id) != nil {
		return session.ErrRequestBinding
	}

	at, found, err := retiredAt(ctx, id)
	if err != nil {
		return err
	}

	if !found || !at.IsZero() {
		return session.ErrRequestBinding
	}

	return nil
}
