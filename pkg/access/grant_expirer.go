package access

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// GrantExpirer ends grants whose expiry has passed.
//
// ExpireGrants ends at most limit expired grants in the namespace of fence.
// The zero fence ends the grants on the installation, and then the entry is in
// the scope @server. It checks the fence in the same transaction. It returns
// the IDs of the grants it ended. It returns namespace.ErrFenced when the fence
// is stale. It returns audit.ErrInvalidEntry when the audit entry is not valid
// for the namespace.
//
// The entry e is a template. The store writes one entry for each grant that it
// ends, in the same transaction, made with ExpiredGrantEntry. A call that ends
// no grant writes no entry. A limit under 1 ends nothing.
type GrantExpirer interface {
	ExpireGrants(ctx context.Context, fence namespace.Fence, now time.Time, limit int, e audit.Entry) ([]string, error)
}

// ExpiredGrantEntry returns the audit entry of the end of one grant: the
// template e with the ID of the grant as ObjectID and the name of the whole
// grant as Object, in the form of GrantRef, so that the entry still says what
// the grant gave. The arguments are the stored texts of the grant.
func ExpiredGrantEntry(e audit.Entry, id, subject, role, object string) audit.Entry {
	e.Object = "grant:" + id + " " + subject + " " + role + " " + object
	e.ObjectID = id

	return e
}
