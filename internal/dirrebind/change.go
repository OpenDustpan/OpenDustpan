package dirrebind

import (
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/session"
)

// ChangeKind says what a caller did with a stored provider.
type ChangeKind string

// The kinds of a change of a stored provider. A change that only disables the
// provider is ChangeDisabled.
const (
	ChangeCreated  ChangeKind = "created"
	ChangeUpdated  ChangeKind = "changed"
	ChangeDisabled ChangeKind = "disabled"
	ChangeDeleted  ChangeKind = "deleted"
)

// Change is a change of the stored provider ID, which has the mode Mode.
type Change struct {
	Mode session.ProviderMode
	Kind ChangeKind
	ID   string
}

// Alerts returns the notification of c for the administrators of the
// installation: one for an LDAP provider, and none for a provider of another
// mode. e is the audit entry of the change. The notification names the
// settings that changed, and never a value of one.
func (c Change) Alerts(e audit.Entry) []notify.Notification {
	if c.Mode != session.ModeLDAP {
		return nil
	}

	summary := fmt.Sprintf("%s %s the LDAP sign-in provider %s.", e.Subject, c.Kind, c.ID)

	keys := make([]string, 0, len(e.Changes))

	for i := range e.Changes {
		if key := e.Changes[i].Key; key != session.ChangeSessionsEnded {
			keys = append(keys, key)
		}
	}

	settings := strings.Join(keys, ", ")
	if c.Kind == ChangeUpdated && settings != "" {
		summary += " Settings: " + settings + "."
	}

	n := notify.Notification{
		ID:       ident.NewID(notify.IDPrefix),
		Type:     notify.SignInProviderChanged,
		Scope:    notify.ServerScope(),
		Object:   notify.NotificationsObject(notify.ServerScope()),
		ObjectID: "",
		Subject:  history.ServerSubject,
		Agent:    "",
		Severity: notify.SeverityCritical,
		Summary:  summary,
		Links:    nil,
		Attributes: map[string]string{
			"provider": c.ID,
			"caller":   e.Subject,
			"change":   string(c.Kind),
			"settings": settings,
		},
		Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}},
		DedupeKey:  "",
		At:         e.At,
		Sequence:   0,
	}

	return []notify.Notification{n.Fit()}
}
