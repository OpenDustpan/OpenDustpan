package notify

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
)

// ReasonCreatorAccess is the reason of a subscription that the dispatcher
// suspends because its creator lost the action to read the scope or the action
// to manage its notifications.
const ReasonCreatorAccess = "the creator lost access"

// CreatorManages reports whether the creator of the subscription sub still
// holds the two actions that a subscription needs: the read action and the
// action to manage notifications, both on the scope of sub. It asks r for a
// notification about the subscriptions of the scope, because that notification
// needs the same two actions (ScopeActions). It returns an error only when r
// cannot decide.
func CreatorManages(ctx context.Context, sub Subscription, r Reader) (bool, error) {
	ok, err := r.CanRead(ctx, sub.CreatedBy, Notification{
		ID: sub.ID, Type: SubscriptionSuspended, Scope: sub.Scope, Object: NotificationsObject(sub.Scope),
		ObjectID: "", Subject: "", Agent: "", Severity: SeverityWarning, Summary: "", Links: nil, Attributes: nil,
		Recipients: nil, DedupeKey: "", At: time.Time{}, Sequence: 0,
	})
	if err != nil {
		return false, fmt.Errorf("access of the creator of %s: %w", sub.ID, err)
	}

	return ok, nil
}

// subscriptionNoticeAttributes returns the attributes of a notice about the
// subscription sub: the subscription, its sink and the reason.
func subscriptionNoticeAttributes(sub Subscription, reason string) map[string]string {
	return map[string]string{"subscription": sub.ID, "sink": sub.Sink, "reason": reason}
}

// SubscriptionFailingNotice returns the notification subscription.suspended
// for the subscription sub, which the dispatcher suspends after its
// deliveries failed for SuspendAfter; e is the audit entry of the suspend.
// The notice goes to the administrators of the scope and to sub.CreatedBy.
// Its object is NotificationsObject of the scope. Its ID is new and random.
// Its dedupe key is "<sub.ID>/suspended/<version>", so a repeated suspend
// appends one notice, and a store that repeats the append adds none. It has
// the shape of SinkChangedNotice.
func SubscriptionFailingNotice(sub Subscription, version int64, e audit.Entry) Notification {
	return Notification{
		ID:       ident.NewID(IDPrefix),
		Type:     SubscriptionSuspended,
		Scope:    sub.Scope,
		Object:   NotificationsObject(sub.Scope),
		ObjectID: sub.ID,
		Subject:  e.Subject,
		Agent:    "",
		Severity: SeverityWarning,
		Summary: "Subscription " + sub.ID + " is suspended: its deliveries failed for 24 hours. " +
			"Resume it to send again.",
		Links:      nil,
		Attributes: subscriptionNoticeAttributes(sub, "suspended"),
		Recipients: []Recipient{
			{Principal: "", Group: "", Admins: true},
			{Principal: sub.CreatedBy, Group: "", Admins: false},
		},
		DedupeKey: sub.ID + "/suspended/" + strconv.FormatInt(version, 10),
		At:        e.At,
		Sequence:  0,
	}.Fit()
}
