// Package sweep deletes the files of the registry that nothing uses: a staged
// file that no publish took, and a content blob that no release names. It
// covers providers, modules and Pulumi plugins, which share the two
// directories of a namespace.
package sweep

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// The schedule of the registry sweep.
const (
	// Name is the name of the schedule.
	Name = "registry.blob-sweep"
	// Kind is the durable kind of the operation that one tick starts.
	Kind durable.Kind = "registry.blob-sweep"
	// Version is the version of Kind.
	Version = 1
	// Interval is the time between two ticks.
	Interval = time.Hour
	// RunBound is the time after which a run stops at the next blob. The next
	// run continues from the stored place.
	RunBound = 30 * time.Minute
	// AuditAction is the action of the audit entry of each run.
	AuditAction = "registry:sweep"
	// DeleteAuditAction is the action of the audit entry of each delete.
	DeleteAuditAction = "registry:sweep-delete"
	// MaxListedKeys is the largest number of deleted keys that the result of
	// one run lists. The audit log of each namespace names each delete.
	MaxListedKeys = 1000
	// recordTimeout bounds the write of the audit entry of a run. The write goes
	// on after the context of the run ended.
	recordTimeout = 5 * time.Second
)

// The reasons of a delete, as its audit entry gives them.
const (
	reasonStaged  = "no publish used the staged file for 24 hours"
	reasonContent = "no release names the content blob and it is older than 24 hours"
)

// BlobFamily names the registry blobs in the audit entry of a refused key.
func BlobFamily() scopeaudit.Family {
	return scopeaudit.Family{Blobs: "registry blob", Dir: "registry"}
}

// ErrInvalid reports a sweeper with a missing part.
var ErrInvalid = errors.New("invalid registry sweep")

var (
	// errHeld stops a run while a backup, a restore or the maintenance mode
	// holds the deletes.
	errHeld = errors.New("blob deletes are held")
	// errBound stops a run at RunBound.
	errBound = errors.New("the run reached its time bound")
	// errNamespace marks the error of a namespace that the walk left behind.
	errNamespace = errors.New("the sweep of a namespace failed")
	// errUndecided marks a denial that the authorizer did not give.
	errUndecided = errors.New("the authorizer could not decide")
)

// Store is the part of registry.Store that the sweep uses.
type Store interface {
	registry.BlobHolds
	registry.SweepCursors
}

// Namespaces lists the namespaces of the installation.
type Namespaces interface {
	// ListNamespaces returns every namespace.
	ListNamespaces(ctx context.Context) ([]namespace.Namespace, error)
}

// Config configures a Sweeper. Every field but OnDeleteWait, Logger and Now is
// required.
type Config struct {
	Store      Store
	Blobs      blob.Store
	Namespaces Namespaces
	// Guard holds the lease of each delete, so that no blob goes away while a
	// backup or a restore runs.
	Guard blobguard.Leases
	// OnDeleteWait receives the reason of each refused lease.
	OnDeleteWait blobguard.WaitCounter
	// Clock reads the clock of the database, which gives the age of a blob.
	Clock blob.DatabaseClock
	// Refusals records a listing that held a key of another namespace.
	Refusals scopeaudit.Recorder
	// Audit takes the entry of each run, in the scope of the installation.
	Audit audit.ServerStore
	// Principal is the identity that the sweep acts as.
	Principal  identity.Principal
	Authorizer identity.Authorizer
	Logger     *slog.Logger
	Now        func() time.Time
}

// Result is what one run did. The durable step stores it, in JSON.
type Result struct {
	// Skipped is the reason of a run that stopped before the end of the walk
	// because it could not trust its clock, was denied, or was held.
	Skipped   string `json:"skipped,omitempty"`
	Principal string `json:"principal"`
	// DeletedKeys holds the first MaxListedKeys deleted keys.
	DeletedKeys []string `json:"deletedKeys"`
	Namespaces  int      `json:"namespaces"`
	Staged      int      `json:"stagedDeleted"`
	Content     int      `json:"contentDeleted"`
	// InUse counts the old content blobs that a publish or a release took
	// between the listing and the delete.
	InUse int `json:"inUse"`
	// Unknown counts the objects that the run kept because their key is not a
	// registry blob or because the store gives no time for them.
	Unknown int `json:"unknown"`
	// Failed counts the deletes, the refused listings and the namespaces that
	// failed. A later run tries them again.
	Failed    int  `json:"failed"`
	Held      bool `json:"held"`
	Bounded   bool `json:"bounded"`
	Truncated bool `json:"truncated"`
	// Stopped is true when the run ended with an error, also after a complete
	// walk with a failed namespace. The runner tries it again.
	Stopped bool `json:"stopped"`
	// From and Next are the places where the walk of the run started and
	// stopped. An empty place is the first namespace.
	From blob.Key `json:"from"`
	Next blob.Key `json:"next"`
	// Restarted is true when the stored place was damaged, so that the walk
	// started at the first namespace.
	Restarted bool `json:"restarted"`
}

func (r *Result) add(key registry.SweepKey) {
	if key.SHA256() == "" {
		r.Staged++
	} else {
		r.Content++
	}

	if len(r.DeletedKeys) < MaxListedKeys {
		r.DeletedKeys = append(r.DeletedKeys, key.Key().String())
	} else {
		r.Truncated = true
	}
}

// Sweeper runs the registry sweep.
type Sweeper struct {
	cfg Config
}

// New returns a Sweeper. It returns ErrInvalid for a missing part: the sweep
// has no default principal and no default authorizer.
func New(cfg Config) (*Sweeper, error) {
	for _, part := range []struct {
		name    string
		missing bool
	}{
		{"store", cfg.Store == nil},
		{"blob store", cfg.Blobs == nil},
		{"namespaces", cfg.Namespaces == nil},
		{"blob delete guard", cfg.Guard == nil},
		{"database clock", cfg.Clock == nil},
		{"refusal recorder", cfg.Refusals == nil},
		{"audit store", cfg.Audit == nil},
		{"principal", cfg.Principal.Subject == ""},
		{"authorizer", cfg.Authorizer == nil},
	} {
		if part.missing {
			return nil, fmt.Errorf("%w: it has no %s", ErrInvalid, part.name)
		}
	}

	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	return &Sweeper{cfg: cfg}, nil
}

// run is the state of one run.
type run struct {
	res   *Result
	claim durable.Claim
	// now is the time of the run on the clock of the database.
	now time.Time
	// start is the time of the run on the clock of the instance.
	start time.Time
}

// Sweep runs the sweep once under claim, the claim of the durable operation of
// the run. It walks the namespaces in the order of their keys from the stored
// place, and stores the place after each page. A run that reaches the last
// namespace removes the place.
//
// It returns an error for a failed listing, a failed read or write of the
// database and a lost claim, so that the runner tries the step again. Such an
// error in one namespace does not stop the walk of the others: the run returns
// the first one at its end. A lost claim and the end of ctx stop the run. A
// failed delete is counted and the walk goes on. Each run appends one audit
// entry in the scope of the installation, also a canceled run, and a denied
// run, which changes nothing and returns an error that wraps
// identity.ErrDenied.
func (s *Sweeper) Sweep(ctx context.Context, claim durable.Claim) (Result, error) {
	res := Result{
		Skipped: "", Principal: s.cfg.Principal.Subject, DeletedKeys: []string{}, Namespaces: 0, Staged: 0,
		Content: 0, InUse: 0, Unknown: 0, Failed: 0, Held: false, Bounded: false, Truncated: false, Stopped: false,
		From: "", Next: "", Restarted: false,
	}
	start := s.cfg.Now()

	if err := s.authorize(ctx); err != nil {
		outcome := audit.OutcomeDenied

		if ctx.Err() != nil {
			// The context ended, for example at a shutdown, so the answer of the
			// authorizer says nothing about the grant. The run still does nothing.
			res.Stopped, outcome = true, audit.OutcomeFailure
		} else {
			res.Skipped = deniedReason(s.cfg.Principal.Subject, err)
		}

		err = errors.Join(err, s.record(ctx, start, &res, outcome))

		return res, err
	}

	now, err := blob.SweepNow(ctx, s.cfg.Clock, start)
	if err != nil {
		res.Skipped = err.Error()
		err = s.record(ctx, start, &res, audit.OutcomeFailure)

		return res, err
	}

	outcome := audit.OutcomeSuccess
	runErr := s.walk(ctx, run{res: &res, claim: claim, now: now, start: start})

	// A held or bounded run ends with no error, so that the runner does not try
	// it again. Its entry still says that a namespace failed.
	if errors.Is(runErr, errNamespace) {
		outcome = audit.OutcomeFailure
	}

	switch {
	case errors.Is(runErr, errHeld):
		res.Held, res.Skipped, runErr = true, "a backup, a restore or the maintenance mode holds the deletes", nil
	case errors.Is(runErr, errBound):
		res.Bounded, runErr = true, nil
	case runErr != nil:
		res.Stopped, outcome = true, audit.OutcomeFailure
	default:
	}

	err = errors.Join(runErr, s.record(ctx, now, &res, outcome))

	return res, err
}

// walk sweeps each namespace from the stored place. A namespace that fails does
// not keep the later ones from their sweep: the walk counts it, goes on, and
// returns the first error at the end. The place is then the first namespace, so
// that the next run reaches the failed one again.
func (s *Sweeper) walk(ctx context.Context, r run) error {
	after, err := s.cfg.Store.SweepCursor(ctx)

	switch {
	case errors.Is(err, registry.ErrInvalid):
		// The place is a hint. A damaged one only costs a walk from the start.
		s.cfg.Logger.WarnContext(ctx, "the registry sweep starts at the first namespace: the stored place is damaged")

		r.res.Restarted, after = true, ""
	case err != nil:
		return fmt.Errorf("registry sweep: %w", err)
	default:
	}

	r.res.From, r.res.Next = after, after

	list, err := s.cfg.Namespaces.ListNamespaces(ctx)
	if err != nil {
		return fmt.Errorf("registry sweep: list the namespaces: %w", err)
	}

	list = slices.Clone(list)
	// The place is a key, so the walk needs the order of the keys. A slash
	// follows the ID there, and "-" and "." sort before it: the keys of "ns-a-b"
	// come before the keys of "ns-a".
	slices.SortFunc(list, func(a, b namespace.Namespace) int {
		return cmp.Compare(a.ID.String()+"/", b.ID.String()+"/")
	})

	var failed error

	for i, ns := range list {
		// A namespace that fails, or that has no file, does not reach the check of
		// the time in page.
		if s.boundOf(r) != nil {
			return errors.Join(failed, s.leaveAfter(ctx, r, list[:i]))
		}

		err := s.namespace(ctx, r, ns, after)
		if err == nil {
			continue
		}

		if errors.Is(err, errBound) {
			return errors.Join(failed, s.leaveAfter(ctx, r, list[:i]))
		}

		if endsRun(ctx, err) {
			return errors.Join(failed, err)
		}

		r.res.Failed++

		s.cfg.Logger.WarnContext(ctx, "the registry sweep failed in a namespace and goes on with the next one",
			slog.String("namespace", ns.Name.String()), slog.Any("error", err))

		if failed == nil {
			failed = fmt.Errorf("%w: %w", errNamespace, err)
		}
	}

	return errors.Join(failed, s.keepPlace(ctx, r, ""))
}

// leaveAfter ends a run at its time bound. It stores the end of the last
// namespace of done as the place, so that the next run starts at the namespace
// after it, also when done holds only namespaces that failed or that have no
// file. It never moves the place back. It returns errBound, or the error of the
// write of the place.
func (s *Sweeper) leaveAfter(ctx context.Context, r run, done []namespace.Namespace) error {
	for _, ns := range slices.Backward(done) {
		end, err := registry.LastSweepKey(ns.ID)
		if err != nil {
			// The ID is damaged, and the run counted the namespace as failed. The
			// namespace before it gives the place.
			continue
		}

		if end.String() > r.res.Next.String() {
			if err := s.keepPlace(ctx, r, end); err != nil {
				return err
			}
		}

		break
	}

	return errBound
}

// endsRun reports whether err ends the whole run and not only the sweep of one
// namespace: the claim is lost, the deletes are held, or ctx ended.
func endsRun(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, durable.ErrClaimLost) || errors.Is(err, errHeld)
}

// target is the namespace that a run sweeps now, with the view that reaches its
// blobs only.
type target struct {
	view *blob.Scoped
	ns   namespace.Namespace
}

// namespace sweeps the two directories of ns, from after when the place is
// inside ns.
func (s *Sweeper) namespace(ctx context.Context, r run, ns namespace.Namespace, after blob.Key) error {
	dirs, err := registry.SweepDirs(ns.ID)
	if err != nil {
		return fmt.Errorf("registry sweep: %w", err)
	}

	view, err := blob.NewScoped(s.cfg.Blobs, ns.ID)
	if err != nil {
		return fmt.Errorf("registry sweep: %w", err)
	}

	swept := false

	for _, dir := range dirs {
		from, done := placeIn(dir, after)
		if done {
			continue
		}

		swept = true

		next, dirErr := s.directory(ctx, r, target{view: view, ns: ns}, dir, from)
		if dirErr != nil {
			return dirErr
		}

		if !next {
			break
		}
	}

	if swept {
		r.res.Namespaces++
	}

	return nil
}

// placeIn returns the key after which the walk of dir starts. It returns true
// when an earlier run swept dir.
func placeIn(dir string, after blob.Key) (blob.Key, bool) {
	if strings.HasPrefix(after.String(), dir) {
		return after, false
	}

	return "", after.String() > dir
}

// directory sweeps the directory dir of a namespace. It returns false when the
// run leaves the namespace.
func (s *Sweeper) directory(ctx context.Context, r run, at target, dir string, from blob.Key) (bool, error) {
	err := blob.WalkPagesAfter(ctx, at.view, dir, from, func(page []blob.Object) error {
		return s.page(ctx, r, at, page)
	})

	switch {
	case errors.Is(err, namespace.ErrFenced):
		// A failover moved the namespace during the run. Its next run has the
		// new fence.
		r.res.Failed++

		s.cfg.Logger.WarnContext(ctx, "the registry sweep left a namespace that failed over",
			slog.String("namespace", at.ns.Name.String()))

		return false, nil
	case errors.Is(err, blob.ErrOutOfScope):
		// The blob store listed a key of another namespace. The view gave no
		// object of that page, so nothing was deleted. The walk goes on with
		// the next directory, so that one bad listing does not stop the sweep of
		// the others.
		recErr := s.cfg.Refusals.RecordOutOfScope(ctx, at.ns.ID, "list", scopeaudit.OutsideNamespace)
		if recErr != nil {
			return false, fmt.Errorf("registry sweep: record a refused listing: %w", recErr)
		}

		r.res.Failed++

		return true, nil
	case err != nil:
		return false, fmt.Errorf("registry sweep of namespace %s: %w", at.ns.Name, err)
	default:
		return true, nil
	}
}

// page deletes the unused blobs of one page and stores the place after the last
// blob that it finished. One read gives the names for the whole page. Only a
// blob that the run deletes gets a transaction of its own: it holds the audit
// entry of the delete, and it checks the claim again, so that a takeover or a
// restore during the page stops the blobs that are left.
func (s *Sweeper) page(ctx context.Context, r run, at target, page []blob.Object) error {
	old, err := s.candidates(ctx, r, at.ns, page)
	if err != nil {
		return err
	}

	for i := range old {
		if err := s.removeAt(ctx, r, at, old, i); err != nil {
			return err
		}
	}

	if last := lastKey(at.ns.ID, page); last != "" {
		if err := s.keepPlace(ctx, r, last); err != nil {
			return err
		}
	}

	return s.boundOf(r)
}

// removeAt removes key at index i of old, and keeps the place of the blob
// before it when the remove stopped the page.
func (s *Sweeper) removeAt(
	ctx context.Context, r run, at target, old []registry.SweepKey, i int,
) error {
	err := s.boundOf(r)
	if err == nil {
		err = s.remove(ctx, r, at, old[i])
	}

	if err == nil || i == 0 || errors.Is(err, durable.ErrClaimLost) {
		return err
	}

	placeErr := s.keepPlace(ctx, r, old[i-1].Key())
	if placeErr != nil && (errors.Is(err, errBound) || errors.Is(err, errHeld)) {
		return placeErr
	}

	return errors.Join(err, placeErr)
}

// lastKey returns the last registry blob of page, or an empty key. A listing
// can hold a key that is not a registry blob. Such a key is no place of the
// walk.
func lastKey(id namespace.ID, page []blob.Object) blob.Key {
	for _, obj := range slices.Backward(page) {
		if key, err := registry.ParseSweepKey(id, obj.Key); err == nil {
			return key.Key()
		}
	}

	return ""
}

// boundOf returns errBound when the run used its time.
func (s *Sweeper) boundOf(r run) error {
	if s.cfg.Now().Sub(r.start) >= RunBound {
		return errBound
	}

	return nil
}

// candidates returns the blobs of page that are old enough and that no release
// named at this time.
func (s *Sweeper) candidates(
	ctx context.Context, r run, ns namespace.Namespace, page []blob.Object,
) ([]registry.SweepKey, error) {
	old := make([]registry.SweepKey, 0, len(page))
	hashes := make([]string, 0, len(page))

	for _, obj := range page {
		key, err := registry.ParseSweepKey(ns.ID, obj.Key)
		if err != nil || obj.ModifiedAt.IsZero() {
			// A key that the registry does not write, or a blob whose age the
			// store does not know. The sweep never deletes either.
			r.res.Unknown++

			continue
		}

		if r.now.Sub(obj.ModifiedAt) < registry.UnusedFileAge {
			continue
		}

		old = append(old, key)

		if key.SHA256() != "" {
			hashes = append(hashes, key.SHA256())
		}
	}

	if len(hashes) == 0 {
		return old, nil
	}

	unnamed, err := s.cfg.Store.UnnamedBlobs(ctx, ns.ID, hashes)
	if err != nil {
		return nil, fmt.Errorf("read the names of the content blobs: %w", err)
	}

	return slices.DeleteFunc(old, func(k registry.SweepKey) bool {
		return k.SHA256() != "" && !slices.Contains(unnamed, k.SHA256())
	}), nil
}

// remove deletes the blob key. The lease of the guard comes first, then the
// transaction that checks the claim, the fence, the releases and the holds and
// that writes the audit entry, and then the delete. The delete runs only under
// the context of the lease.
func (s *Sweeper) remove(ctx context.Context, r run, at target, key registry.SweepKey) error {
	d := registry.NewBlobDelete(key, r.claim)

	leaseCtx, release, err := blobguard.HoldLease(ctx, s.cfg.Guard, d.Holder(), s.cfg.Now)
	if err != nil {
		s.cfg.OnDeleteWait.Count(err)

		// Only a running backup or restore holds the deletes. Another error,
		// for example of the database, is a failure of the sweep.
		if _, held := errors.AsType[*blobguard.WaitError](err); held {
			return fmt.Errorf("%w: %w", errHeld, err)
		}

		return fmt.Errorf("registry sweep: %w", err)
	}

	defer func() {
		if releaseErr := release(ctx); releaseErr != nil {
			s.cfg.Logger.WarnContext(ctx, "blob delete lease not released", slog.Any("error", releaseErr))
		}
	}()

	err = s.cfg.Store.TakeBlobDelete(leaseCtx, d, at.ns.Fence(), s.deleteEntry(ctx, r, at.ns, key))

	switch {
	case errors.Is(err, registry.ErrBlobInUse):
		r.res.InUse++

		return nil
	case errors.Is(err, maintenance.ErrInMaintenance):
		return fmt.Errorf("%w: %w", errHeld, err)
	case err != nil:
		return fmt.Errorf("allow the delete of a registry blob: %w", err)
	default:
	}

	if err = at.view.Delete(leaseCtx, key.Key()); err != nil {
		// The end of this delete is not known, so its hold stays until it ends
		// by itself. A later run tries again.
		r.res.Failed++

		s.cfg.Logger.WarnContext(ctx, "the registry sweep could not delete a blob",
			slog.String("key", key.Key().String()), slog.Any("error", err))

		return nil
	}

	r.res.add(key)

	// The delete succeeded. Give the store time to release the hold even
	// when the scheduler canceled the run during the delete.
	endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()

	if err = s.cfg.Store.EndBlobDelete(endCtx, d, at.ns.Fence()); err != nil {
		// The blob is gone. The hold only keeps a publish of the same content
		// back until it ends by itself.
		s.cfg.Logger.WarnContext(ctx, "the hold of a registry blob delete did not end: it ends by itself",
			slog.Duration("after", registry.DeleteHoldTTL), slog.Any("error", err))
	}

	return nil
}

// keepPlace stores after as the place of the walk. The store refuses the write
// in maintenance mode, which holds the run and is no failure.
func (s *Sweeper) keepPlace(ctx context.Context, r run, after blob.Key) error {
	if err := s.cfg.Store.SetSweepCursor(ctx, r.claim, after); err != nil {
		if errors.Is(err, maintenance.ErrInMaintenance) {
			return fmt.Errorf("%w: %w", errHeld, err)
		}

		return fmt.Errorf("registry sweep: %w", err)
	}

	r.res.Next = after

	return nil
}

// authorize asks whether the principal may sweep the registry blobs of the
// installation. An authorizer that fails is a denial.
func (s *Sweeper) authorize(ctx context.Context) error {
	err := s.cfg.Authorizer.Authorize(ctx, s.cfg.Principal, identity.ActionServerSweepRegistry, identity.ServerObject())
	if err == nil {
		return nil
	}

	subject := s.cfg.Principal.Subject
	if errors.Is(err, identity.ErrDenied) {
		return fmt.Errorf("%s may not %s: %w", subject, identity.ActionServerSweepRegistry, err)
	}

	return fmt.Errorf("%s may not %s: %w: %w: %w",
		subject, identity.ActionServerSweepRegistry, identity.ErrDenied, errUndecided, err)
}

// deniedReason returns the audit reason of a denied run. It holds no text of
// err.
func deniedReason(subject string, err error) string {
	if errors.Is(err, errUndecided) {
		return fmt.Sprintf("denied: the authorizer could not decide for %s and %s",
			subject, identity.ActionServerSweepRegistry)
	}

	return fmt.Sprintf("denied: %s may not %s", subject, identity.ActionServerSweepRegistry)
}

// deleteEntry is the audit entry of one delete, in the log of its namespace.
func (s *Sweeper) deleteEntry(
	ctx context.Context, r run, ns namespace.Namespace, key registry.SweepKey,
) audit.Entry {
	e := s.entry(ctx, r.now, ns.Name)
	e.Action, e.Object, e.Reason = DeleteAuditAction, key.Key().String(), reasonContent

	if key.SHA256() == "" {
		e.Reason = reasonStaged
	}

	return e
}

// record appends the audit entry of the run. A run whose context ended, for
// example at a shutdown, gets its entry too.
func (s *Sweeper) record(ctx context.Context, at time.Time, res *Result, outcome audit.Outcome) error {
	e := s.entry(ctx, at, audit.ServerScope)
	e.Action, e.Object, e.Outcome = AuditAction, Name, outcome

	e.Reason = fmt.Sprintf(
		"%d namespaces swept, %d staged files deleted, %d content blobs deleted, %d in use, %d kept unknown, %d failed",
		res.Namespaces, res.Staged, res.Content, res.InUse, res.Unknown, res.Failed,
	)
	if res.Stopped {
		e.Reason += ", ended with an error: the run is tried again"
	}

	if res.Bounded {
		e.Reason += ", stopped at the time bound"
	}

	if res.Skipped != "" {
		e.Reason = res.Skipped + ": " + e.Reason
	}

	if runes := []rune(e.Reason); len(runes) > audit.MaxReasonLen {
		e.Reason = string(runes[:audit.MaxReasonLen])
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()

	if _, err := s.cfg.Audit.AppendServer(ctx, e); err != nil {
		return fmt.Errorf("append the audit entry of the registry sweep: %w", err)
	}

	return nil
}

func (s *Sweeper) entry(ctx context.Context, at time.Time, scope namespace.Name) audit.Entry {
	return audit.Entry{
		At: at.UTC(), Namespace: scope, Subject: s.cfg.Principal.Subject, IDPSubject: "", TokenID: "",
		Action: "", Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "",
		UserAgent: "", Channel: audit.ChannelFrom(ctx), Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		PrincipalKind: audit.PrincipalKindService, JobID: "", Reason: "", Origin: nil,
	}
}
