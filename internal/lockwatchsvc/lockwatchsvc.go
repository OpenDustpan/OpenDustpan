// Package lockwatchsvc finds locks that stay on a unit for too long and
// appends the notification lock.held-too-long for each one.
//
// A run reads each namespace, its limit (the namespace setting
// lock.heldTooLongLimit) and the locked units of the inventory projection.
// The projection carries the lock of the tool (an OpenTofu lock or a running
// Pulumi update) and the manual lock that covers the unit, each with the time
// when its holder took it. A lock that is older than the limit gets one
// notification. The dedupe key of the notification names the lock and the
// time when its holder took it, so the outbox keeps one notification for each
// lock: a later run, and a run on another instance, append nothing new. A
// lock that is released and taken again has a new time and starts a new
// count.
//
// The service changes no lock. It only reads and reports.
package lockwatchsvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/setting"
)

// The schedule of the check. The name and the kind match, so the operation
// key names its schedule and its tick.
const (
	// ScheduleName is the name of the durable schedule of the check.
	ScheduleName = "lock-held-too-long"
	// Kind is the durable kind of the check.
	Kind durable.Kind = ScheduleName
	// Version is the version of the kind.
	Version = 1
	// Interval is the time between two runs of the check.
	Interval = time.Minute
)

// pageSize is the number of locked units that one inventory read returns.
const pageSize = 500

// The kinds of lock that a notification names in its attribute "lock".
const (
	lockTool   = "tool"
	lockManual = "manual"
)

// ErrConfig reports a Config with a missing dependency.
var ErrConfig = errors.New("lockwatch: invalid config")

// errUnknownKind reports a manual lock of a kind that the check does not
// know.
var errUnknownKind = errors.New("lockwatch: the manual lock kind is not known")

// errForeignRow reports an inventory row or a manual lock object of another
// namespace than the namespace that the run reads.
var errForeignRow = errors.New("lockwatch: the inventory row belongs to another namespace")

// errOtherUnit reports a manual lock of a unit that is not the unit of its
// inventory row, or a row with no stable ID of its unit.
var errOtherUnit = errors.New("lockwatch: the manual lock does not name the unit of its inventory row")

// errNoObjectID reports a manual lock of a collection with no stable ID.
var errNoObjectID = errors.New("lockwatch: the manual lock has no ID of its object")

// Namespaces lists the namespaces of the installation. namespace.Store
// implements it.
type Namespaces interface {
	ListNamespaces(ctx context.Context) ([]namespace.Namespace, error)
}

// Settings reads the effective value of a setting. setting.Service
// implements it.
type Settings interface {
	Effective(ctx context.Context, scope setting.Scope, key string) (setting.Item, error)
}

// Outbox appends notifications. notify.Outbox implements it.
type Outbox interface {
	Append(ctx context.Context, fence namespace.Fence, ns []notify.Notification) error
}

// Config holds the dependencies of a Service. Each one is required, except
// Now and Log.
type Config struct {
	Namespaces Namespaces
	Units      inventory.UnitQuerier
	Settings   Settings
	Outbox     Outbox
	// Now gives the time of a run. Nil means time.Now.
	Now func() time.Time
	// Log receives the lines of the service. Nil means slog.Default.
	Log *slog.Logger
}

// Service runs the check.
type Service struct {
	namespaces Namespaces
	units      inventory.UnitQuerier
	settings   Settings
	outbox     Outbox
	now        func() time.Time
	log        *slog.Logger
}

// New returns a Service. It returns ErrConfig when a required dependency is
// nil.
func New(cfg Config) (*Service, error) {
	if cfg.Namespaces == nil || cfg.Units == nil || cfg.Settings == nil || cfg.Outbox == nil {
		return nil, fmt.Errorf("%w: namespaces, units, settings and outbox are required", ErrConfig)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}

	return &Service{
		namespaces: cfg.Namespaces, units: cfg.Units, settings: cfg.Settings, outbox: cfg.Outbox,
		now: now, log: log,
	}, nil
}

// CheckAll runs the check for each namespace. A failure in one namespace does
// not stop the others. It returns the joined errors, so the durable runner
// counts a failed run.
func (s *Service) CheckAll(ctx context.Context) error {
	all, err := s.namespaces.ListNamespaces(ctx)
	if err != nil {
		return fmt.Errorf("list namespaces: %w", err)
	}

	var errs []error

	for i := range all {
		if checkErr := s.Check(ctx, &all[i]); checkErr != nil {
			errs = append(errs, fmt.Errorf("namespace %s: %w", all[i].Name, checkErr))
		}
	}

	return errors.Join(errs...)
}

// Check runs the check for one namespace. It gives the outbox one
// notification for each lock that is older than the limit. The outbox skips a
// notification whose dedupe key it holds already. A row that fails a check
// sends no notification and makes Check return an error, after the other rows
// of the namespace.
func (s *Service) Check(ctx context.Context, ns *namespace.Namespace) error {
	limit, err := s.limit(ctx, ns.Name)
	if err != nil {
		return err
	}

	notes, errs, err := s.collect(ctx, ns, limit)
	if err != nil {
		return err
	}

	if err := s.append(ctx, ns, notes); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// collect reads the locked units of ns page by page and returns the
// notifications of the locks that are older than limit, one for each dedupe
// key, and the error of each row that fails a check. It returns an error of
// its own when a read fails.
func (s *Service) collect(ctx context.Context, ns *namespace.Namespace, limit time.Duration) (
	[]notify.Notification, []error, error,
) {
	now := s.now().UTC()
	seen := map[string]bool{}

	var (
		notes []notify.Notification
		errs  []error
	)

	for after := ""; ; {
		page, err := s.units.QueryUnits(ctx, inventory.UnitQuery{
			Namespace: ns.Name, After: after, Labels: nil, Units: nil, States: []inventory.State{inventory.StateLocked},
			Limit: pageSize, RestrictUnits: false, RestrictStates: true,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("read locked units: %w", err)
		}

		for i := range page {
			found, rowErr := notices(ns, &page[i], now, limit)
			if rowErr != nil {
				errs = append(errs, rowErr)

				continue
			}

			notes = appendNew(notes, seen, found)
		}

		if len(page) < pageSize {
			return notes, errs, nil
		}

		after = page[len(page)-1].UnitID
	}
}

// appendNew appends each notification of found whose dedupe key is not in
// seen, and marks its key.
func appendNew(notes []notify.Notification, seen map[string]bool, found []notify.Notification) []notify.Notification {
	for i := range found {
		if !seen[found[i].DedupeKey] {
			seen[found[i].DedupeKey] = true
			notes = append(notes, found[i])
		}
	}

	return notes
}

// append gives notes to the outbox. A fence that another instance moved is
// no error: the next run looks again.
func (s *Service) append(ctx context.Context, ns *namespace.Namespace, notes []notify.Notification) error {
	if len(notes) == 0 {
		return nil
	}

	err := s.outbox.Append(ctx, ns.Fence(), notes)
	if errors.Is(err, namespace.ErrFenced) {
		s.log.LogAttrs(ctx, slog.LevelDebug, "lockwatch: skipped a namespace that changed",
			slog.String("namespace", ns.Name.String()))

		return nil
	}

	if err != nil {
		return fmt.Errorf("append notifications: %w", err)
	}

	return nil
}

// limit reads the limit of the namespace. An effective value that does not
// parse fails the check of the namespace: the check sends no notification
// with a limit that nobody set.
func (s *Service) limit(ctx context.Context, ns namespace.Name) (time.Duration, error) {
	item, err := s.settings.Effective(ctx, setting.NamespaceScope(ns), SettingLimit)
	if err != nil {
		return 0, fmt.Errorf("read the setting %s: %w", SettingLimit, err)
	}

	limit, err := ParseLimit(item.Value)
	if err != nil {
		return 0, fmt.Errorf("the setting %s: %w", SettingLimit, err)
	}

	return limit, nil
}

// notices returns the notifications of one inventory row: one for the lock of
// the tool and one for the manual lock, when each is older than limit.
func notices(ns *namespace.Namespace, e *inventory.Entry, now time.Time, limit time.Duration) (
	[]notify.Notification, error,
) {
	// Defense in depth: the inventory query names the namespace, and the store
	// filters by it. This check stays so that a row of another namespace never
	// gives a notification in the scope of this namespace, whatever the store
	// does.
	if e.Namespace != ns.Name {
		return nil, fmt.Errorf("%w: unit %s", errForeignRow, e.UnitID)
	}

	var out []notify.Notification

	if e.Lock != nil && heldTooLong(e.Lock.Since, now, limit) {
		obj, err := identity.UnitObject(e.Tool, e.Namespace, e.Name)
		if err != nil {
			return nil, fmt.Errorf("unit %s: %w", e.UnitID, err)
		}

		out = append(out, toolNotice(ns, e, obj, now, limit))
	}

	if e.ManualLock != nil && heldTooLong(e.ManualLock.Since, now, limit) {
		note, err := manualNotice(ns, e, now, limit)
		if err != nil {
			return nil, fmt.Errorf("unit %s: %w", e.UnitID, err)
		}

		out = append(out, note)
	}

	return out, nil
}

// heldTooLong reports whether a lock taken at since is older than limit at
// now. A lock with no time is never older than the limit.
func heldTooLong(since, now time.Time, limit time.Duration) bool {
	return !since.IsZero() && now.Sub(since) > limit
}

// toolNotice returns the notification of the lock of the tool on e.
func toolNotice(
	ns *namespace.Namespace, e *inventory.Entry, obj identity.Object, now time.Time, limit time.Duration,
) notify.Notification {
	ref := obj.String()
	age := ageOf(e.Lock.Since, now)

	return notice(ns, &noticeSpec{
		object: ref, objectID: e.UnitID,
		summary: "The lock of " + e.Lock.Holder + " on " + ref + " is held for " + age +
			", which is more than the limit of " + limit.String() + ".",
		dedupe: string(notify.LockHeldTooLong) + "/tool/" + e.UnitID + "/" + millis(e.Lock.Since),
		attrs: map[string]string{
			"lock": lockTool, "unit": ref, "holder": e.Lock.Holder, "operation": e.Lock.Operation,
			"since": e.Lock.Since.UTC().Format(time.RFC3339), "age": age, "limit": limit.String(),
		},
		at: now,
	})
}

// manualNotice returns the notification of the manual lock of e. The lock is on
// a unit, a collection or the namespace, so one notification names the
// object of the lock, whatever the number of units that it covers. The dedupe
// key names the object by its stable ID, so a rename gives no second
// notification.
func manualNotice(ns *namespace.Namespace, e *inventory.Entry, now time.Time, limit time.Duration) (
	notify.Notification, error,
) {
	m := e.ManualLock

	obj, objectID, err := manualObject(ns, e)
	if err != nil {
		return notify.Notification{}, err
	}

	ref := obj.String()
	age := ageOf(m.Since, now)

	return notice(ns, &noticeSpec{
		object: ref, objectID: objectID,
		summary: "The manual lock of " + m.Holder + " on " + ref + " is held for " + age +
			", which is more than the limit of " + limit.String() + ".",
		dedupe: string(notify.LockHeldTooLong) + "/manual/" + m.Kind + "/" + objectID + "/" + millis(m.Since),
		attrs: map[string]string{
			"lock": lockManual, "kind": m.Kind, "object": ref, "holder": m.Holder, "reason": m.Reason,
			"since": m.Since.UTC().Format(time.RFC3339), "age": age, "limit": limit.String(),
		},
		at: now,
	}), nil
}

// collectionObject returns the object obj of the collection lock m and its
// stable ID.
func collectionObject(m *inventory.ManualLock, obj identity.Object) (identity.Object, string, error) {
	// Defense in depth: the store builds the object from the kind. This
	// check stays so that a damaged row never reports a unit with no ID.
	if !obj.IsCollection() {
		return identity.Object{}, "", fmt.Errorf("%w: collection lock on %q", errUnknownKind, m.Object)
	}

	// Defense in depth: the reader of a notification refuses a collection
	// with no ID. This check stays so that such a notification is never
	// written.
	if m.ObjectID == "" {
		return identity.Object{}, "", fmt.Errorf("%w: collection lock on %q", errNoObjectID, m.Object)
	}

	return obj, m.ObjectID, nil
}

// manualObject returns the object of the manual lock of e and its stable ID.
// It refuses an object of another namespace, a unit that is not the unit of the
// row, a collection with no ID and an unknown kind: fail closed.
func manualObject(ns *namespace.Namespace, e *inventory.Entry) (identity.Object, string, error) {
	m := e.ManualLock

	switch manuallock.Kind(m.Kind) {
	case manuallock.KindNamespace:
		// Defense in depth: the store fills the object of a namespace lock with
		// the namespace of the row. This check stays so that a lock of another
		// namespace never reports in this scope.
		if m.Object != ns.Name.String() {
			return identity.Object{}, "", fmt.Errorf("%w: manual lock on %q", errForeignRow, m.Object)
		}

		return identity.NamespaceObject(ns.Name), ns.ID.String(), nil
	case manuallock.KindCollection, manuallock.KindUnit:
		obj, err := identity.ParseObject(m.Object)
		if err != nil {
			return identity.Object{}, "", fmt.Errorf("manual lock object: %w", err)
		}

		// Defense in depth: the store builds the object from the row of this
		// namespace. This check stays so that a lock of another namespace never
		// reports in this scope.
		if obj.Namespace() != ns.Name {
			return identity.Object{}, "", fmt.Errorf("%w: manual lock on %q", errForeignRow, m.Object)
		}

		if manuallock.Kind(m.Kind) == manuallock.KindCollection {
			return collectionObject(m, obj)
		}

		// Defense in depth: the store builds the object of a unit lock from the
		// unit of the row, and the reader of a notification refuses a unit with
		// no ID. This check stays so that the ID of one unit never goes out with
		// the name of another one.
		if e.UnitID == "" || m.Object != e.Reference() {
			return identity.Object{}, "", fmt.Errorf("%w: manual lock on %q", errOtherUnit, m.Object)
		}

		return obj, e.UnitID, nil
	default:
		return identity.Object{}, "", fmt.Errorf("%w: %q", errUnknownKind, m.Kind)
	}
}

// noticeSpec is the part of a notification that changes from lock to lock.
type noticeSpec struct {
	at       time.Time
	attrs    map[string]string
	object   string
	objectID string
	summary  string
	dedupe   string
}

// notice returns the notification of spec in the scope of ns. It goes to the
// administrators of the namespace, and to each subscription whose filter
// matches it.
func notice(ns *namespace.Namespace, spec *noticeSpec) notify.Notification {
	return notify.Notification{
		ID: ident.NewID(notify.IDPrefix), Type: notify.LockHeldTooLong, Scope: notify.NewNamespaceScope(ns.ID, ns.Name),
		Object: spec.object, ObjectID: spec.objectID, Subject: history.ServerSubject, Agent: "",
		Severity: notify.SeverityWarning, Summary: spec.summary, Links: nil, Attributes: spec.attrs,
		Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}},
		DedupeKey:  spec.dedupe, At: spec.at, Sequence: 0,
	}.Fit()
}

// ageOf returns the age of a lock taken at since, in whole seconds.
func ageOf(since, now time.Time) string {
	return now.Sub(since).Truncate(time.Second).String()
}

// millis returns t as Unix milliseconds, the precision of the stores.
func millis(t time.Time) string {
	return strconv.FormatInt(t.UnixMilli(), 10)
}
