package profile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// The name, the kind, the version and the interval of the schedule of the
// purge of deleted profiles. The name and the kind match, as for the other
// schedules of the server.
const (
	// RetentionExpiryName is the name of the schedule of the purge.
	RetentionExpiryName = "profile.retention-expiry"
	// KindRetentionExpiry is the durable kind of the operation that one tick of
	// the schedule starts.
	KindRetentionExpiry durable.Kind = RetentionExpiryName
	// RetentionExpiryVersion is the version of KindRetentionExpiry.
	RetentionExpiryVersion = 1
	// RetentionExpiryInterval is the time between two ticks of the schedule.
	RetentionExpiryInterval = time.Hour
)

// Notifier appends notifications to the outbox of a namespace.
type Notifier interface {
	Append(ctx context.Context, fence namespace.Fence, ns []notify.Notification) error
}

// PurgeResult is what one run of the purge did. The durable step of the
// schedule stores it, in JSON, as its output.
type PurgeResult struct {
	// Purged is the number of profiles that the run purged.
	Purged int `json:"purged"`
	// Denied is the number of profiles that the run kept because the
	// principal of the run may not purge in their namespace.
	Denied int `json:"denied"`
	// Failed is the number of profiles whose purge failed for another
	// reason. The next run tries them again.
	Failed int `json:"failed"`
}

// Purge runs one pass of the purge as the principal of by: it reads at most
// MaxPurgePage deleted profiles whose recovery window ended, and purges each
// one in its own transaction, with an audit entry of the action
// profile:purge. A profile that a restore took back before the purge is not
// an error. Each purge needs profile:purge on the namespace of the profile:
// a refusal writes an audit entry with the outcome denied and keeps the
// profile. It returns the counts, and an error when a read or a purge failed.
func (s *Service) Purge(ctx context.Context, by *Actor) (PurgeResult, error) {
	res := PurgeResult{Purged: 0, Denied: 0, Failed: 0}
	now := s.now().UTC()

	due, err := s.store.Expired(ctx, now, MaxPurgePage)
	if err != nil {
		return res, fmt.Errorf("list expired profiles: %w", err)
	}

	var errs []error

	for i := range due {
		purgeErr := s.purgeOne(ctx, by, &due[i], now)

		switch {
		case purgeErr == nil:
			res.Purged++
		case errors.Is(purgeErr, errPurgeDenied):
			res.Denied++
		case errors.Is(purgeErr, ErrNotFound):
			// A restore took the profile back after the read.
		default:
			res.Failed++

			errs = append(errs, purgeErr)
		}
	}

	return res, errors.Join(errs...)
}

// errPurgeDenied marks a purge that the authorizer refused. Purge counts it
// and does not return it.
var errPurgeDenied = errors.New("purge denied")

// purgeOne purges the deleted profile d as the principal of by.
func (s *Service) purgeOne(ctx context.Context, by *Actor, d *Deleted, now time.Time) error {
	fence, err := s.fence(ctx, d.Namespace)
	if err != nil {
		return err
	}

	e := s.entry(by, record{
		ns: d.Namespace, action: identity.ActionProfilePurge, id: d.ID, name: d.Name, rev: 0,
		kind: audit.KindChange, reason: "the recovery window ended at " + d.PurgeAfter.UTC().Format(time.RFC3339),
	})

	// Each purge needs the stored grant of its namespace: a revoke stops the
	// purge of that namespace only. An error of the authorizer denies too.
	if authErr := s.authz.Authorize(ctx, by.Principal, identity.ActionProfilePurge,
		identity.NamespaceObject(d.Namespace)); authErr != nil {
		e.Kind, e.Outcome = audit.KindSecurity, audit.OutcomeDenied
		e.Reason = "denied: " + by.Principal.Subject + " may not " + string(identity.ActionProfilePurge)

		if _, appendErr := s.audit.Append(ctx, fence, e); appendErr != nil {
			return fmt.Errorf("record denied purge of %s: %w", d.ID, appendErr)
		}

		return fmt.Errorf("%w: %s: %w", errPurgeDenied, d.ID, authErr)
	}

	at := Anchor{Namespace: d.Namespace, ID: d.ID, Latest: 0}
	if err = s.store.Purge(ctx, at, now, fence, []audit.Entry{e}); err != nil {
		return fmt.Errorf("purge profile %s: %w", d.ID, err)
	}

	return nil
}

// notice is one notification of a change of a profile.
type notice struct {
	typ     notify.Type
	p       Profile
	summary string
	attrs   map[string]string
}

// notifyChange appends the notification n after the write that it reports. A
// failure is logged and never fails the write.
func (s *Service) notifyChange(ctx context.Context, a *Actor, n notice) {
	if s.notifier == nil {
		s.logger.LogAttrs(ctx, slog.LevelInfo, "profile: the notice was not sent: the server has no outbox",
			slog.String("type", string(n.typ)), slog.String("profile", string(n.p.ID)))

		return
	}

	ns, err := s.namespaces.GetNamespace(ctx, n.p.Namespace)
	if err != nil {
		s.logger.LogAttrs(ctx, slog.LevelWarn, "profile: could not read the namespace of a notice",
			slog.String("type", string(n.typ)), slog.String("profile", string(n.p.ID)))

		return
	}

	at := s.now().UTC()
	attrs := map[string]string{"namespace": ns.Name.String(), "profile": string(n.p.Name), "profile-id": string(n.p.ID)}

	for k, v := range n.attrs {
		attrs[k] = v
	}

	note := notify.Notification{
		ID: ident.NewID(notify.IDPrefix), Type: n.typ, Scope: notify.NewNamespaceScope(ns.ID, ns.Name),
		Object: identity.NamespaceObject(ns.Name).String(), ObjectID: string(n.p.ID), Subject: a.Principal.Subject,
		Agent: "", Severity: notify.SeverityInfo, Summary: n.summary, Links: nil, Attributes: attrs,
		Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}},
		DedupeKey:  string(n.typ) + ":" + string(n.p.ID) + ":" + at.Format(time.RFC3339Nano), At: at, Sequence: 0,
	}

	if err = s.notifier.Append(ctx, ns.Fence(), []notify.Notification{note.Fit()}); err != nil {
		s.logger.LogAttrs(ctx, slog.LevelWarn, "profile: could not append a notice",
			slog.String("type", string(n.typ)), slog.String("profile", string(n.p.ID)),
			slog.String("error", err.Error()))
	}
}
