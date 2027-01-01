package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/identity"
)

// maxHintGrants bounds the grants that one hint names.
const maxHintGrants = 5

// breakGlassHintError is a refusal with the text that tells the caller which
// grant to revoke first. Its error text is the text of the refusal.
type breakGlassHintError struct {
	refusal error
	hint    string
}

// Error implements error.
func (e *breakGlassHintError) Error() string { return e.refusal.Error() }

// Unwrap lets errors.Is match the refusal.
func (e *breakGlassHintError) Unwrap() error { return e.refusal }

// WithBreakGlassHint returns refusal with a hint when the break-glass actions
// of a gate in error are the only actions that a caller with the reach holder
// does not hold, and the caller can revoke each grant that gives them. target
// is the reach that the caller must cover, and missing holds the actions of
// target that the caller does not hold.
//
// It returns refusal as it is in each other case, also when a read fails: the
// hint helps the reader, and it never allows the request. It names a grant only
// to a caller who manages the access of its object with a grant of its own. A
// right that the caller has only as a service principal does not count.
func WithBreakGlassHint(ctx context.Context, refusal error, holder, target Reach, missing []HeldAction) error {
	if refusal == nil || len(missing) == 0 {
		return refusal
	}

	if !holdsForHint(ctx, holder, identity.ActionInstallationGrantGateBreaker, identity.ServerObject()) {
		return refusal
	}

	grants := make([]string, 0, len(missing))

	for i := range missing {
		text, ok := breakGlassGrant(ctx, holder, target, &missing[i])
		if !ok {
			return refusal
		}

		grants = append(grants, text)
	}

	more := ""
	if len(grants) > maxHintGrants {
		more = fmt.Sprintf(", and %d more", len(grants)-maxHintGrants)
		grants = grants[:maxHintGrants]
	}

	return &breakGlassHintError{
		refusal: refusal,
		hint:    "revoke " + strings.Join(grants, ", ") + more + " first, then try again",
	}
}

// breakGlassGrant returns the text that names the grant of target that gives
// held, and false when held is no break-glass action of a gate in error or the
// caller with the reach holder cannot revoke the grant.
func breakGlassGrant(ctx context.Context, holder, target Reach, held *HeldAction) (string, bool) {
	kind, known := KindOf(held.Object)
	if !known || !slices.Contains(breakGateActions(), held.Action) {
		return "", false
	}

	if !holdsForHint(ctx, holder, manageAccessAction(kind), held.Object) {
		return "", false
	}

	entry := target.entries[reachTarget(held.Object)]
	if entry == nil {
		return "", false
	}

	// The grant of a service principal comes first: the trust of a group needs
	// the end of that grant only. Each other check needs the end of all of them.
	grantID := entry.asPrincipal[held.Action]
	if grantID == "" {
		grantID = entry.own[held.Action]
	}

	object := strconv.Quote(held.Object.String())
	if held.Object.IsServer() {
		object = "the installation"
	}

	return fmt.Sprintf("the grant %q, which gives %s on %s", grantID, held.Action, object), true
}

// holdsForHint reports whether holder has action on obj with a grant of its
// own. A read that fails answers false, so the refusal then has no hint.
func holdsForHint(ctx context.Context, holder Reach, action identity.Action, obj identity.Object) bool {
	ok, err := holder.ownHas(ctx, action, obj)

	return err == nil && ok
}

// BreakGlassHint returns the hint that err carries, or an empty text.
func BreakGlassHint(err error) string {
	if e, ok := errors.AsType[*breakGlassHintError](err); ok {
		return e.hint
	}

	return ""
}
