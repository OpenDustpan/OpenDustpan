package profile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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

// Purge runs one pass of the purge as the principal of by. It reads the
// deleted profiles whose retention period ended, page by page, and purges
// each one in its own transaction, with an audit entry of the action
// profile:purge, up to MaxPurgePage purges and MaxPurgeScan profiles read in
// one pass. A profile that a restore took back before the purge is not an
// error. Each purge needs profile:purge on the namespace of the profile: a
// refusal writes an audit entry with the outcome denied and keeps the
// profile, and the pass skips the other profiles of that namespace, so a
// namespace with no grant does not stop the purge of the other namespaces.
// It returns the profiles that it purged, and an error when a read or a
// purge failed. The next pass tries a failed or denied profile again.
func (s *Service) Purge(ctx context.Context, by *Actor) ([]Deleted, error) {
	pass := purgePass{by: by, now: s.now().UTC(), denied: map[namespace.Name]bool{}, purged: nil, errs: nil}

	var (
		after *ExpiredCursor
		read  int
	)

	for len(pass.purged) < MaxPurgePage && read < MaxPurgeScan {
		due, err := s.store.Expired(ctx, pass.now, after, MaxPurgePage)
		if err != nil {
			return pass.purged, errors.Join(append(pass.errs, fmt.Errorf("list expired profiles: %w", err))...)
		}

		read += len(due)

		for i := range due {
			if len(pass.purged) >= MaxPurgePage {
				break
			}

			s.purgeDue(ctx, &pass, &due[i])
		}

		if len(due) < MaxPurgePage {
			break
		}

		after = ExpiredCursorOf(&due[len(due)-1])
	}

	return pass.purged, errors.Join(pass.errs...)
}

// MaxPurgeScan is the most deleted profiles that one pass of Purge reads.
const MaxPurgeScan = 100 * MaxPurgePage

// purgePass is the state of one pass of Purge: its principal and time, the
// namespaces that denied the purge in the pass, the profiles that it purged
// and the errors.
type purgePass struct {
	by     *Actor
	now    time.Time
	denied map[namespace.Name]bool
	purged []Deleted
	errs   []error
}

// purgeDue purges the deleted profile d, unless the pass found its namespace
// denied, and records the outcome in the pass.
func (s *Service) purgeDue(ctx context.Context, pass *purgePass, d *Deleted) {
	if pass.denied[d.Namespace] {
		return
	}

	err := s.purgeOne(ctx, pass.by, d, pass.now)

	switch {
	case err == nil:
		pass.purged = append(pass.purged, *d)
	case errors.Is(err, errPurgeDenied):
		// The entry of the denial is in the audit log. The pass skips the
		// other profiles of the namespace.
		pass.denied[d.Namespace] = true
	case errors.Is(err, ErrNotFound):
		// A restore took the profile back after the read.
	default:
		pass.errs = append(pass.errs, err)
	}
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
		kind: audit.KindChange, reason: "the retention period ended at " + d.PurgeAfter.UTC().Format(time.RFC3339),
	})

	// Each purge needs the stored grant of its namespace: a revoke stops the
	// purge of that namespace only. An error of the authorizer denies too.
	authErr := s.authz.Authorize(ctx, by.Principal, identity.ActionProfilePurge, identity.NamespaceObject(d.Namespace))
	if authErr != nil {
		e.Kind, e.Outcome = audit.KindSecurity, audit.OutcomeDenied
		e.Reason = "denied: " + by.Principal.Subject + " may not " + string(identity.ActionProfilePurge)

		if _, appendErr := s.audit.Append(ctx, fence, e); appendErr != nil {
			s.lostRefusal(ctx, identity.ActionProfilePurge, audit.OutcomeDenied)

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

// lifecycleNotice is one notification of a change of a profile.
type lifecycleNotice struct {
	typ     notify.Type
	p       Profile
	summary string
	attrs   map[string]string
}

// notifyChange appends the notification n after the write that it reports. A
// failure is logged and never fails the write.
func (s *Service) notifyChange(ctx context.Context, a *Actor, n lifecycleNotice) {
	if s.notifier == nil {
		s.logger.LogAttrs(ctx, slog.LevelInfo, "profile: the notice was not sent: the server has no outbox",
			slog.String("type", string(n.typ)), slog.String(keyProfile, string(n.p.ID)))

		return
	}

	ns, err := s.namespaces.GetNamespace(ctx, n.p.Namespace)
	if err != nil {
		s.logger.LogAttrs(ctx, slog.LevelWarn, "profile: could not read the namespace of a notice",
			slog.String("type", string(n.typ)), slog.String(keyProfile, string(n.p.ID)))

		return
	}

	at := s.now().UTC()
	attrs := map[string]string{
		"namespace":  ns.Name.String(),
		keyProfile:   string(n.p.Name),
		"profile-id": string(n.p.ID),
	}

	maps.Copy(attrs, n.attrs)

	note := notify.Notification{
		ID: ident.NewID(notify.IDPrefix), Type: n.typ, Scope: notify.NewNamespaceScope(ns.ID, ns.Name),
		Object: identity.NamespaceObject(ns.Name).String(), ObjectID: string(n.p.ID), Subject: a.Principal.Subject,
		Agent: "", Severity: notify.SeverityInfo, Summary: n.summary, Links: nil, Attributes: attrs,
		Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}},
		DedupeKey:  string(n.typ) + ":" + string(n.p.ID) + ":" + at.Format(time.RFC3339Nano), At: at, Sequence: 0,
	}

	if err = s.notifier.Append(ctx, ns.Fence(), []notify.Notification{note.Fit()}); err != nil {
		s.logger.LogAttrs(ctx, slog.LevelWarn, "profile: could not append a notice",
			slog.String("type", string(n.typ)), slog.String(keyProfile, string(n.p.ID)),
			slog.String("error", err.Error()))
	}
}
