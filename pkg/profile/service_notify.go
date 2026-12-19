package profile

import (
	"context"
	"log/slog"
	"maps"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
)

// notice is one notification of a change of a profile.
type notice struct {
	typ     notify.Type
	p       Profile
	subject string
	summary string
	// dedupe makes the dedupe key unique for the change.
	dedupe string
	attrs  map[string]string
}

// notify appends the notification of a change that the store wrote. The
// notification holds the names of the profile and of the change, and never a
// value. A failure is logged and never fails the change that it reports.
// Without a Notifier, the service logs that the notification was not sent.
func (s *Service) notify(ctx context.Context, n *notice) {
	if s.notifier == nil {
		s.logger.LogAttrs(ctx, slog.LevelInfo,
			"profile: the notification was not sent: the server has no outbox for notifications",
			slog.String("type", string(n.typ)), slog.String("namespace", n.p.Namespace.String()),
			slog.String("profile", string(n.p.Name)))

		return
	}

	ns, err := s.namespaces.GetNamespace(ctx, n.p.Namespace)
	if err != nil {
		s.notifyFailed(ctx, n, err)

		return
	}

	attrs := map[string]string{"namespace": n.p.Namespace.String(), "profile": string(n.p.Name)}
	maps.Copy(attrs, n.attrs)

	note := notify.Notification{
		ID: ident.NewID(notify.IDPrefix), Type: n.typ, Scope: notify.NewNamespaceScope(ns.ID, ns.Name),
		Object: identity.NamespaceObject(ns.Name).String(), ObjectID: string(n.p.ID), Subject: n.subject,
		Agent: "", Severity: notify.SeverityInfo, Summary: n.summary, Links: nil, Attributes: attrs,
		Recipients: nil, DedupeKey: string(n.typ) + ":" + string(n.p.ID) + ":" + n.dedupe,
		At: s.now().UTC(), Sequence: 0,
	}

	if err = s.notifier.Append(ctx, ns.Fence(), []notify.Notification{note.Fit()}); err != nil {
		s.notifyFailed(ctx, n, err)
	}
}

// notifyFailed logs a notification that could not be appended.
func (s *Service) notifyFailed(ctx context.Context, n *notice, err error) {
	s.logger.LogAttrs(ctx, slog.LevelWarn, "profile: could not append a notification",
		slog.String("type", string(n.typ)), slog.String("namespace", n.p.Namespace.String()),
		slog.String("profile", string(n.p.Name)), slog.String("error", err.Error()))
}
