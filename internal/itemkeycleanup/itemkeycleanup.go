// Package itemkeycleanup is the orphan cleanup of item key blobs. It deletes the
// wrapped item keys that no committed record names, after a grace period of
// secret.ItemKeyBlobGracePeriod. The rule is in secret.ItemKeyBlobs.
package itemkeycleanup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// The limits of one run.
const (
	// batchSize is the number of blobs that one lease of the blob deletes covers.
	batchSize = 100
	// maxPerNamespace bounds the blobs that one run deletes in one namespace. The
	// next run goes on.
	maxPerNamespace = 1000
	// correctionTimeout bounds the entry that corrects a count. The entry also
	// runs after the end of a run, so it must not hold back a shutdown.
	correctionTimeout = 5 * time.Second
)

// ErrMissingDependency reports a Config with no value for a required field.
var ErrMissingDependency = errors.New("item key cleanup: missing dependency")

// errHeld stops a run when a backup or a restore runs, or when the guard of the
// blob deletes cannot tell.
var errHeld = errors.New("item key cleanup: a backup or a restore holds the blob deletes back")

// errChanged reports a namespace that was made again, restored or moved during a
// run. What the run read before does not hold any more.
var errChanged = fmt.Errorf("item key cleanup: the namespace changed during the run: %w", namespace.ErrFenced)

// Namespaces reads the namespaces of the server. namespace.Service implements it.
type Namespaces interface {
	// List returns every namespace.
	List(ctx context.Context) ([]namespace.Namespace, error)
	// WritableHere returns the namespace name. It returns namespace.ErrNotHome
	// when another installation is its primary installation.
	WritableHere(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// Entries appends the audit entries of the cleanup. audit.Store implements it.
type Entries interface {
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

// Config holds the dependencies of a Cleaner. Each field but OnDeleteWait is
// required.
type Config struct {
	// Blobs holds the rule and deletes the blobs.
	Blobs *secret.ItemKeyBlobs
	// Records reads which blobs have a record.
	Records secret.ItemKeyBlobRecords
	// Namespaces lists the namespaces to clean.
	Namespaces Namespaces
	// Guard holds the leases of the blob deletes.
	Guard blobguard.Leases
	// Entries takes the audit entries.
	Entries Entries
	// Principal is the housekeeping principal of the cleanup.
	Principal identity.Principal
	// Authorizer decides each namespace from the stored grants of Principal.
	Authorizer identity.Authorizer
	Logger     *slog.Logger
	// Now is the clock of the server. It times the leases.
	Now func() time.Time
	// Clock is the clock of the database. The age of a blob counts from it, as the
	// store ends a late write of an item key by the same clock. So the wrong clock
	// of one server cannot make a young blob look old.
	Clock blob.DatabaseClock
	// OnDeleteWait receives the reason of each refused lease. Nil counts nothing.
	OnDeleteWait blobguard.WaitCounter
}

// Cleaner runs the cleanup.
type Cleaner struct {
	cfg Config
}

// Result is what one run did: the output of its durable step.
type Result struct {
	// Namespaces counts the namespaces that the run looked at.
	Namespaces int `json:"namespaces"`
	// Deleted counts the deleted blobs.
	Deleted int `json:"deleted"`
	// Denied counts the namespaces that refused the principal.
	Denied int `json:"denied"`
	// NotHome counts the namespaces with another primary installation. Only that
	// installation has all their records, so the run deletes nothing there.
	NotHome int `json:"notHome"`
	// Failed counts the namespaces that met an error.
	Failed int `json:"failed"`
	// Held is true when a backup or a restore stopped the run.
	Held bool `json:"held"`
	// Capped is true when a namespace has more orphans than one run deletes.
	Capped bool `json:"capped"`
}

// New returns a Cleaner. It returns ErrMissingDependency when a required field is
// missing, or when Principal is not a service principal with a subject of its own.
func New(cfg *Config) (*Cleaner, error) {
	if cfg.Blobs == nil || cfg.Records == nil || cfg.Namespaces == nil || cfg.Guard == nil {
		return nil, fmt.Errorf("%w: blobs, records, namespaces and guard", ErrMissingDependency)
	}

	if cfg.Entries == nil || cfg.Authorizer == nil || cfg.Logger == nil {
		return nil, fmt.Errorf("%w: entries, authorizer and logger", ErrMissingDependency)
	}

	if err := checkClocks(cfg); err != nil {
		return nil, err
	}

	// Defense in depth: the server passes principal.Housekeeping. This check stays
	// so that no caller runs the cleanup with no principal, a person or a server
	// subject. It does not rely on the authorizer.
	if cfg.Principal.Subject == "" || strings.HasPrefix(cfg.Principal.Subject, "@") ||
		cfg.Principal.Kind != identity.KindService {
		return nil, fmt.Errorf("%w: housekeeping principal", ErrMissingDependency)
	}

	return &Cleaner{cfg: *cfg}, nil
}

// checkClocks returns ErrMissingDependency when cfg lacks a clock.
func checkClocks(cfg *Config) error {
	if cfg.Now == nil || cfg.Clock == nil {
		return fmt.Errorf("%w: the clocks of the server and the database", ErrMissingDependency)
	}

	return nil
}

// Run cleans each namespace one time. A denial or an error in one namespace is
// counted and logged, and the run goes on with the next one. A backup or a
// restore stops the run, and the next run goes on. Run returns an error when it
// cannot list the namespaces and when ctx ends.
func (c *Cleaner) Run(ctx context.Context) (Result, error) {
	var res Result

	list, err := c.cfg.Namespaces.List(ctx)
	if err != nil {
		return res, fmt.Errorf("item key cleanup: list the namespaces: %w", err)
	}

	for i := range list {
		res.Namespaces++

		cleanErr := c.clean(ctx, &list[i], &res)
		if ctx.Err() != nil {
			return res, fmt.Errorf("item key cleanup: %w", ctx.Err())
		}

		if errors.Is(cleanErr, errHeld) {
			res.Held = true

			break
		}

		c.count(ctx, &list[i], cleanErr, &res)
	}

	c.cfg.Logger.InfoContext(
		ctx,
		"item key cleanup: the run ended",
		slog.Int("namespaces", res.Namespaces),
		slog.Int("deleted", res.Deleted),
		slog.Int("denied", res.Denied),
		slog.Int(
			"not_home",
			res.NotHome,
		),
		slog.Int("failed", res.Failed),
		slog.Bool("held", res.Held),
		slog.Bool("capped", res.Capped),
	)

	return res, nil
}

// count counts the error of one namespace and logs it. The log line does not hold
// the text of the error, which can name a blob key or hold driver detail.
func (c *Cleaner) count(ctx context.Context, ns *namespace.Namespace, err error, res *Result) {
	if err == nil {
		return
	}

	if errors.Is(err, namespace.ErrNotHome) {
		res.NotHome++

		c.cfg.Logger.InfoContext(ctx, "item key cleanup: another installation is the primary of a namespace",
			slog.String("namespace", ns.Name.String()))

		return
	}

	denied := errors.Is(err, identity.ErrDenied)
	if denied {
		res.Denied++
	} else {
		res.Failed++
	}

	c.cfg.Logger.WarnContext(ctx, "item key cleanup: stopped in a namespace",
		slog.String("namespace", ns.Name.String()), slog.Bool("denied", denied),
		slog.Bool("address_refused", errors.Is(err, ipallow.ErrAddressNotAllowed)),
		slog.Bool("clock_skew", errors.Is(err, secret.ErrItemKeyBlobClockSkew) || errors.Is(err, blob.ErrClockSkew)),
		slog.Bool("fenced", errors.Is(err, namespace.ErrFenced)))
}

// clean deletes the orphans of the namespace ns.
func (c *Cleaner) clean(ctx context.Context, ns *namespace.Namespace, res *Result) error {
	if err := c.home(ctx, ns); err != nil {
		return err
	}

	if err := c.authorize(ctx, ns); err != nil {
		return err
	}

	// SweepNow fails when the clocks of the database and of the server do not
	// agree, and the rule fails when the blob store does not agree with this time.
	now, err := blob.SweepNow(ctx, c.cfg.Clock, c.cfg.Now())
	if err != nil {
		return fmt.Errorf("read the clock of the database: %w", err)
	}

	garbage, err := c.cfg.Blobs.Garbage(ctx, ns.ID, c.cfg.Records, now)
	if err != nil {
		return fmt.Errorf("select the orphans: %w", err)
	}

	if len(garbage) > maxPerNamespace {
		garbage = garbage[:maxPerNamespace]
		res.Capped = true
	}

	for batch := range slices.Chunk(garbage, batchSize) {
		n, batchErr := c.deleteBatch(ctx, ns, batch)
		res.Deleted += n

		if batchErr != nil {
			return batchErr
		}
	}

	return nil
}

// home reads the namespace ns again. It returns namespace.ErrNotHome when another
// installation is its primary: the records here can be older than the blobs, so a
// blob with no record here can have one there. It returns errChanged when the ID
// or the failover version is another one than that of ns.
func (c *Cleaner) home(ctx context.Context, ns *namespace.Namespace) error {
	now, err := c.cfg.Namespaces.WritableHere(ctx, ns.Name)
	if err != nil {
		return fmt.Errorf("read the namespace: %w", err)
	}

	if now.ID != ns.ID || now.Fence() != ns.Fence() {
		return errChanged
	}

	return nil
}

// deleteBatch deletes batch under one lease of the blob deletes. After the
// release, it corrects the audit entry of a batch that deleted fewer blobs, so
// that a slow audit store holds no restore back.
func (c *Cleaner) deleteBatch(ctx context.Context, ns *namespace.Namespace, batch []blob.Key) (int, error) {
	n, correction, err := c.withLease(ctx, ns, batch)
	if correction != "" {
		err = errors.Join(err, c.correct(ctx, ns, correction))
	}

	return n, err
}

// withLease runs deleteLeased under a lease and releases it, also after a panic.
func (c *Cleaner) withLease(
	ctx context.Context, ns *namespace.Namespace, batch []blob.Key,
) (int, string, error) {
	leaseCtx, release, err := blobguard.HoldLease(ctx, c.cfg.Guard, ident.NewID("dlt-"), c.cfg.Now)
	if err != nil {
		c.cfg.OnDeleteWait.Count(err)

		return 0, "", fmt.Errorf("%w: %w", errHeld, err)
	}

	defer func() {
		// The row of a lease ends on its own, so a failed release only holds a
		// restore back for the rest of the lease time.
		if releaseErr := release(context.WithoutCancel(ctx)); releaseErr != nil {
			c.cfg.Logger.WarnContext(ctx, "item key cleanup: blob delete lease not released",
				slog.String("namespace", ns.Name.String()))
		}
	}()

	return c.deleteLeased(leaseCtx, ns, batch)
}

// deleteLeased deletes batch. ctx is the context of the lease. It checks the
// namespace again, and it appends the audit entry before the first delete. It
// returns the number of deleted blobs, and the text that corrects the entry when
// the entry says more.
func (c *Cleaner) deleteLeased(
	ctx context.Context, ns *namespace.Namespace, batch []blob.Key,
) (int, string, error) {
	// Defense in depth: clean checks this before the listing. This check stays
	// because the namespace can change between two batches. It does not rely on the
	// fence of the entry.
	if err := c.home(ctx, ns); err != nil {
		return 0, "", err
	}

	reason := fmt.Sprintf("item key blobs with no record, older than %s: %d to delete",
		secret.ItemKeyBlobGracePeriod, len(batch))
	if err := c.append(ctx, ns, audit.OutcomeSuccess, reason); err != nil {
		// The store can commit an entry and still answer with an error. Then the
		// log says that blobs go, and none does.
		return 0, fmt.Sprintf("0 of %d deleted", len(batch)), err
	}

	n, err := c.cfg.Blobs.DeleteGarbage(ctx, ns.ID, c.cfg.Records, batch)
	if err != nil {
		// A delete can end in the blob store and still answer with an error.
		return n, fmt.Sprintf("at least %d of %d deleted", n, len(batch)), fmt.Errorf("delete the orphans: %w", err)
	}

	if n < len(batch) {
		return n, fmt.Sprintf("%d of %d deleted, the others have a record now", n, len(batch)), nil
	}

	return n, "", nil
}

// correct appends the entry of a batch that deleted fewer blobs than its first
// entry says. It also runs when ctx ended, so that the count is on record. A
// failed append is in the log with the count.
func (c *Cleaner) correct(ctx context.Context, ns *namespace.Namespace, count string) error {
	entryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), correctionTimeout)
	defer cancel()

	err := c.append(entryCtx, ns, audit.OutcomeSuccess, "item key cleanup stopped: "+count)
	if err != nil {
		c.cfg.Logger.ErrorContext(ctx, "item key cleanup: the entry with the number of deleted blobs is missing",
			slog.String("namespace", ns.Name.String()), slog.String("count", count))
	}

	return err
}

// authorize asks whether the principal may clean ns. An authorizer that fails is
// a denial. Each denial appends one entry with the outcome denied.
func (c *Cleaner) authorize(ctx context.Context, ns *namespace.Namespace) error {
	action := identity.ActionNamespaceCleanUpItemKeys

	err := c.cfg.Authorizer.Authorize(ctx, c.cfg.Principal, action, identity.NamespaceObject(ns.Name))
	if err == nil {
		return nil
	}

	denial := fmt.Errorf("clean up the item keys of %s: %w: %w", ns.Name, identity.ErrDenied, err)

	return errors.Join(denial, c.append(ctx, ns, audit.OutcomeDenied, c.denialReason(err)))
}

// denialReason names the cause of a denial, so that a person knows what to change.
// It never holds the text of err, which can hold driver detail.
func (c *Cleaner) denialReason(err error) string {
	action := identity.ActionNamespaceCleanUpItemKeys

	switch {
	case errors.Is(err, ipallow.ErrAddressNotAllowed):
		return fmt.Sprintf("denied: the IP allowlist of the namespace refuses %s: the server has no client address "+
			"for its own runs", action)
	case errors.Is(err, identity.ErrDenied):
		return fmt.Sprintf("denied: %s may not %s", c.cfg.Principal.Subject, action)
	default:
		return fmt.Sprintf("denied: the server could not decide whether %s may %s", c.cfg.Principal.Subject, action)
	}
}

// append appends an entry of the cleanup in ns, under its fence. The entry names
// no blob key.
func (c *Cleaner) append(ctx context.Context, ns *namespace.Namespace, outcome audit.Outcome, reason string) error {
	entry := audit.Entry{
		At: c.cfg.Now().UTC(), Namespace: ns.Name, Subject: c.cfg.Principal.Subject, IDPSubject: "", TokenID: "",
		Action: string(identity.ActionNamespaceCleanUpItemKeys), Object: identity.NamespaceObject(ns.Name).String(),
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelFrom(ctx), Kind: audit.KindChange, Outcome: outcome, RequestID: "",
		ObjectID: ns.ID.String(), PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		PrincipalKind: audit.PrincipalKindService, JobID: "", Reason: reason, Origin: nil,
	}

	if _, err := c.cfg.Entries.Append(ctx, ns.Fence(), entry); err != nil {
		return fmt.Errorf("append the audit entry of the item key cleanup: %w", err)
	}

	return nil
}
