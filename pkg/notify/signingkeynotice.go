package notify

import (
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
)

// SigningKeyNotice returns the notification sink.signing-key-changed for a
// write of the sink s that adds or deletes a signing key, and false for a write
// that keeps the keys and for a new sink. refs are the secret refs of the
// stored sink before the write, version is the version that the write stores,
// and e is its audit entry. The notice names each key by its ID and never
// holds a value. It goes to the administrators of the scope. Its object is
// NotificationsObject of the scope, so only a principal that can manage the
// notifications of the scope reads it. The store of Subscriptions.PutSink
// appends it in the transaction of the change. The dedupe key has the time of the
// change too, because a restore of a backup makes a version repeat.
func (s Sink) SigningKeyNotice(refs []string, version int64, e audit.Entry) (Notification, bool) {
	var none Notification

	if s.Kind != SinkWebhook || len(refs) == 0 {
		return none, false
	}

	before, after := refs[1:], s.SigningKeyIDs()
	added := slices.DeleteFunc(slices.Clone(after), func(id string) bool { return slices.Contains(before, id) })
	deleted := slices.DeleteFunc(slices.Clone(before), func(id string) bool { return slices.Contains(after, id) })

	if len(added) == 0 && len(deleted) == 0 {
		return none, false
	}

	attributes := map[string]string{sinkAttribute: s.ID}
	if len(added) > 0 {
		attributes["signing-key.added"] = strings.Join(added, ",")
	}

	if len(deleted) > 0 {
		attributes["signing-key.deleted"] = strings.Join(deleted, ",")
	}

	return Notification{
		ID:         ident.NewID(IDPrefix),
		Type:       SigningKeyChanged,
		Scope:      s.Scope,
		Object:     NotificationsObject(s.Scope),
		ObjectID:   s.ID,
		Subject:    e.Subject,
		Agent:      "",
		Severity:   SeverityWarning,
		Summary:    "The signing keys of sink " + s.ID + " changed.",
		Links:      nil,
		Attributes: attributes,
		Recipients: []Recipient{{Principal: "", Group: "", Admins: true}},
		DedupeKey: s.ID + "/signing-key-changed/" + strconv.FormatInt(
			version,
			10,
		) + "/" + strconv.FormatInt(
			e.At.UnixMilli(),
			10,
		),
		At:       e.At,
		Sequence: 0,
	}.Fit(), true
}
