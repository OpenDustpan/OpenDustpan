package dustpan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/store/jobcheck"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	blobcache "opendustpan.org/opendustpan/pkg/blob/cache"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var (
	// errBackupNeedsExporter reports a backup target with a namespace store
	// that cannot capture exports.
	errBackupNeedsExporter = errors.New("backup target needs a namespace store that captures exports")
	// errBackupNeedsOwners reports a backup target with a namespace store that
	// cannot read the workspaces of state versions.
	errBackupNeedsOwners = errors.New(
		"backup target needs a namespace store that reads the workspaces of state versions",
	)
	// errBackupNeedsRegistry reports a backup target with a namespace store
	// that cannot track backups.
	errBackupNeedsRegistry = errors.New("backup target needs a namespace store that tracks backups")
	// errBackupNeedsOperations reports a backup target with a namespace store
	// that keeps no durable operations.
	errBackupNeedsOperations = errors.New("backup target needs a namespace store that keeps durable operations")
	// errRestoreNeedsLive reports a backup target with a namespace store
	// that cannot check, apply or fence a restore.
	errRestoreNeedsLive = errors.New("backup target needs a namespace store that restores")
	// errRestoreNeedsOperations reports a backup target with a namespace store
	// that cannot track restores.
	errRestoreNeedsOperations = errors.New(
		"backup target needs a namespace store with durable operations that cancel before a step",
	)
	// errRestoreNeedsLeases reports a backup target with a namespace store
	// that cannot hold the leases of the blob deletes.
	errRestoreNeedsLeases = errors.New(
		"backup target needs a namespace store that holds the blob delete leases",
	)
)

// backupSettings holds the backup target that NewServer gives to the backup
// and the restore service, and the switches of a restore of a dev backup.
type backupSettings struct {
	target          blob.Store
	targetName      string
	allowDevBackups bool
	allowDevHint    string
}

// defaultBackupSettings returns the backup settings before the options: no
// backup target and no restore of a dev backup.
func defaultBackupSettings() backupSettings {
	return backupSettings{target: nil, targetName: "", allowDevBackups: false, allowDevHint: ""}
}

// WithBackupTarget sets the backup target that holds blobs/<key>,
// backups/<id>/sql/<table>.jsonl.gz and backups/<id>/manifest.json (ADR 30 decision 5).
// target is the opened target store, for example a blob/fs store for
// "dir:/path". name is the target setting for operators, for example
// "dir:/var/backups": the backups table keeps it. Empty name with a target
// keeps the empty name. Nil target means no backup target is configured and
// NewServer builds no backup service. It is the only way the target gets in:
// no request field, header or query value sets it.
func WithBackupTarget(target blob.Store, name string) Option {
	return func(o *settings) { o.backup.target, o.backup.targetName = target, name }
}

// WithAllowDevBackups lets a production installation restore a backup of a
// dev installation. The restore then removes the dev people and their data
// from the staged data and warns. The default is false. Only code sets it: no
// environment variable, configuration file or API setting reaches this option,
// and an embedder passes it in Go code only.
func WithAllowDevBackups(allow bool) Option {
	return func(o *settings) { o.backup.allowDevBackups = allow }
}

// WithAllowDevHint sets the words that the refusal of a dev backup uses to
// name how to allow it, for example the flag in code quotes. An empty hint
// leaves the sentence out. The default is empty.
func WithAllowDevHint(hint string) Option {
	return func(o *settings) { o.backup.allowDevHint = hint }
}

// backupInputs holds the values that newBackupService reads. The assembly
// fills each field; the backup area reads no other value.
type backupInputs struct {
	// settings holds the backup target and its name.
	settings backupSettings
	// store is the namespace store. It must also capture exports, track
	// backups, read the installation kind and keep durable operations.
	store      namespace.Store
	blobs      blob.Store
	workspaces *workspace.Service
	// watch records the claims of the backup operations, or is nil.
	watch   *workerWatch
	owner   string
	lease   time.Duration
	version string
	now     func() time.Time
	logger  *slog.Logger
}

// newBackupService builds the installation backup service when a backup
// target is configured, else returns nil. The exporter and the registry come
// from the namespace store: every SQL adapter serves all ports from one
// database connection. A nil target means no backup target is configured.
func newBackupService(in backupInputs) (*backup.Service, error) {
	if in.settings.target == nil {
		//nolint:nilnil // Nil without an error means no backup target is configured.
		return nil, nil
	}

	exporter, ok := in.store.(backup.PortableExporter)
	if !ok {
		return nil, errBackupNeedsExporter
	}

	registry, ok := in.store.(backup.Registry)
	if !ok {
		return nil, errBackupNeedsRegistry
	}

	// A store that cannot read its kind cannot run a restore either: the
	// error names every port of backup.RestoreLive that the store lacks.
	kinds, ok := in.store.(backup.KindReader)
	if !ok {
		return nil, restoreLiveError(in.store)
	}

	maxSQL := int64(0)
	if strings.HasPrefix(strings.TrimSpace(in.settings.targetName), "s3://") {
		maxSQL = backup.S3ObjectLimit
	}

	var opener backup.StateOpener
	if in.workspaces != nil {
		owners, hasOwners := in.store.(workspace.StateOwners)
		if !hasOwners {
			return nil, errBackupNeedsOwners
		}

		states, statesErr := in.workspaces.ForBackup(owners)
		if statesErr != nil {
			return nil, fmt.Errorf("open state for the backup: %w", statesErr)
		}

		opener = uncachedStateOpener{states: states}
	}

	ops, err := backupOperations(in.store, in.watch)
	if err != nil {
		return nil, err
	}

	service, err := backup.NewService(backup.Config{
		Exporter:    exporter,
		Jobs:        jobcheck.Checker{},
		Kinds:       kinds,
		Registry:    registry,
		Blobs:       in.blobs,
		StateOpener: opener,
		Target:      in.settings.target,
		TargetName:  in.settings.targetName,
		Now:         in.now,
		Version:     in.version,
		MaxSQLBytes: maxSQL,
		Operations:  ops,
		Owner:       in.owner,
		Lease:       in.lease,
		Logger:      in.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("backup service: %w", err)
	}

	return service, nil
}

// registerBackupMetrics adds the metrics of the backups to registry and counts
// the failures of backups. A server with no backup target has no such metrics,
// because it makes no backup.
func registerBackupMetrics(registry *metrics.Registry, backups *backup.Service, now func() time.Time) {
	if backups == nil {
		return
	}

	causes := make([]string, 0, len(backup.FailureCauses()))
	for _, cause := range backup.FailureCauses() {
		causes = append(causes, string(cause))
	}

	failures := metrics.RegisterBackups(registry, causes, backups.LastGood, now)

	backups.OnFailure(func(_ backup.ID, end backup.End) { failures.Inc(string(end.Failure.Cause())) })
}

// backupOperations returns the durable operations of the namespace store,
// where the backup operations live next to the backup rows. With a watch,
// its claims go through the claim recorder of the worker watch, so a worker
// that runs only a backup still writes its heartbeat.
//
//nolint:ireturn // The port is the result: the store adapters and the tracking wrapper both serve it.
func backupOperations(store namespace.Store, watch *workerWatch) (durable.Store, error) {
	p, ok := store.(durableStoreProvider)
	if !ok || p == nil {
		return nil, errBackupNeedsOperations
	}

	ops := p.DurableOperationsPort()
	if ops == nil {
		return nil, errBackupNeedsOperations
	}

	if watch != nil {
		return trackingOps{Store: ops, watch: watch}, nil
	}

	return ops, nil
}

// RestoreStagingStore is the staging port a namespace store must implement
// when WithBackupTarget sets a non-nil target. Both built-in stores implement
// this port. A server without a backup target does not need it.
type RestoreStagingStore interface {
	backup.RestoreStaging
}

// restoreInputs holds the values that newRestoreService reads. The assembly
// fills each field; the backup area reads no other value.
type restoreInputs struct {
	// settings holds the backup target and the switches of a restore of a
	// dev backup.
	settings backupSettings
	// store is the namespace store. It must also serve each port of
	// backup.RestoreLive and keep durable operations that cancel before a
	// step.
	store namespace.Store
	blobs blob.Store
	// watch records the claims of the restore operations, or is nil.
	watch *workerWatch
	// backups takes the backup of the live data before the apply. maint is
	// the maintenance service. chain is the audit chain, or nil when the
	// chain is off.
	backups      *backup.Service
	maint        *maintenance.Service
	chain        *auditChain
	key          secret.Wrapper
	installation string
	owner        string
	lease        time.Duration
	now          func() time.Time
	logger       *slog.Logger
	// accessSetting reads the stored text of the restore access setting, or is
	// nil when the installation keeps no settings.
	accessSetting func(ctx context.Context) (string, error)
	// accessSettingStatic says whether the static layer sets that setting.
	accessSettingStatic func(ctx context.Context) (bool, error)
	// signInPath is the rule of a sign-in path that the swap of a restore
	// applies to the restored rows.
	signInPath setting.Guard
}

// newRestoreService builds the installation restore service when a backup
// target is configured, else returns nil. The live store, the registry and
// the check ports come from the namespace store: every SQL adapter serves
// all ports from one database connection. The backup service takes the
// backup of the live data before the apply. A nil target means no backup
// target is configured.
func newRestoreService(in restoreInputs) (*backup.RestoreService, error) {
	if in.settings.target == nil {
		//nolint:nilnil // Nil without an error means no backup target is configured.
		return nil, nil
	}

	if in.backups == nil {
		return nil, errBackupNeedsRegistry
	}

	// The compiler checks that backup.RestoreLive holds the ports of the dev
	// data rules, and this assertion checks the namespace store at the start.
	// A store that lacks one of them cannot run a restore, and the server does
	// not start: a production restore never skips the kind check, the strip or
	// the report because a port is missing.
	live, ok := in.store.(backup.RestoreLive)
	if !ok {
		return nil, restoreLiveError(in.store)
	}

	ops, err := backupOperations(in.store, in.watch)
	if err != nil {
		return nil, err
	}

	if _, ok := ops.(durable.StepCanceler); !ok {
		return nil, errRestoreNeedsOperations
	}

	// The after-apply step waits for zero live leases of the blob deleters
	// before it checks the named blobs, and this assertion checks the
	// namespace store at the start. A store that cannot hold the leases
	// cannot run a restore, and the server does not start a restore service
	// without it: a restore that skipped the wait could find a blob that the
	// restored data names deleted. Defense in depth: the constructor of
	// RestoreService refuses a nil port too.
	leases, isLeases := in.store.(blobguard.Leases)
	if !isLeases {
		return nil, errRestoreNeedsLeases
	}

	hooks, err := restoreHooksOf(in)
	if err != nil {
		return nil, err
	}

	service, err := backup.NewRestoreService(backup.RestoreConfig{
		Live:         live,
		Operations:   ops,
		Backups:      in.backups,
		Maintenance:  in.maint,
		Blobs:        in.blobs,
		Leases:       leases,
		Target:       in.settings.target,
		Key:          in.key,
		Installation: in.installation,
		AfterApply:   hooks.after,
		Admit:        hooks.admit,

		AllowDevBackups: in.settings.allowDevBackups,
		AllowDevHint:    in.settings.allowDevHint,
		Owner:           in.owner,
		Lease:           in.lease,
		CleanupLockWait: 0,
		RetryBase:       0,
		Now:             in.now,
		Logger:          in.logger,

		AccessSetting: in.accessSetting, AccessSettingStatic: in.accessSettingStatic,
		Guard: in.signInPath,
	})
	if err != nil {
		return nil, fmt.Errorf("restore service: %w", err)
	}

	return service, nil
}

// restoreHooks holds the hooks of a restore.
type restoreHooks struct {
	// after converges the restored data after the swap: the steps of the
	// audit chain and of the server.
	after func(context.Context) error
	// admit refuses a restore while a change of the audit chain waits for an
	// approval.
	admit func(context.Context) error
}

// restoreHooksOf returns the hooks of a restore of in.
func restoreHooksOf(in restoreInputs) (restoreHooks, error) {
	admit, err := restoreMinimumAdmit(in.store)
	if err != nil {
		return restoreHooks{}, err
	}

	var steps []restoreStep
	if in.chain != nil {
		admit = admitBoth(admit, in.chain.admitRestore)
		steps = append(steps, in.chain.afterRestore)

		if in.chain.checkpoints != nil {
			serverAudit, err := serverAuditOf(in.store)
			if err != nil {
				return restoreHooks{}, err
			}

			steps = append(steps, newEpochAfterRestore(in.chain.checkpoints, serverAudit, in.now))
		}
	}

	return restoreHooks{after: afterRestore(steps...), admit: admit}, nil
}

// restoreLiveError returns errRestoreNeedsLive with the name of each port of
// backup.RestoreLive that store lacks.
func restoreLiveError(store any) error {
	var missing []string

	check := func(name string, ok bool) {
		if !ok {
			missing = append(missing, name)
		}
	}

	_, ok := store.(minimumChecker)
	check("MinimumChecker", ok)

	_, ok = store.(backup.PortableExporter)
	check("PortableExporter", ok)

	_, ok = store.(backup.KeyPeeker)
	check("KeyPeeker", ok)

	_, ok = store.(backup.KindReader)
	check("KindReader", ok)

	_, ok = store.(backup.Fencer)
	check("Fencer", ok)

	_, ok = store.(backup.RestoreOperations)
	check("RestoreOperations", ok)

	_, ok = store.(RestoreStagingStore)
	check("RestoreStaging", ok)

	return fmt.Errorf("%w: the store lacks %s", errRestoreNeedsLive, strings.Join(missing, ", "))
}

// restoreStep is one after-apply step of a restore.
type restoreStep func(ctx context.Context) error

// afterRestore returns the after-apply step of a restore that runs every
// step in order, also after a step fails, and joins their errors. So a
// failed step never skips the comparison of the restored audit log with the
// state of the chain.
func afterRestore(steps ...restoreStep) restoreStep {
	return func(ctx context.Context) error {
		var errs []error

		for _, step := range steps {
			if err := step(ctx); err != nil {
				errs = append(errs, err)
			}
		}

		return errors.Join(errs...)
	}
}

// uncachedStateOpener opens OpenTofu state blobs for the backup copy check
// without the blob cache, so the check reads the stored bytes and a backup
// does not fill the cache.
type uncachedStateOpener struct {
	states *workspace.BackupStates
}

// PrepareStateBlobs implements backup.StateOpener: the returned function
// opens the blobs under keys with the rows and the keys that one read of each
// kind loaded.
func (o uncachedStateOpener) PrepareStateBlobs(
	ctx context.Context, keys []blob.Key,
) (func(ctx context.Context, key blob.Key) (io.ReadCloser, error), error) {
	page, err := o.states.PrepareStateBlobs(blobcache.WithoutCache(ctx), keys)
	if err != nil {
		return nil, fmt.Errorf("prepare state blobs: %w", err)
	}

	return func(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
		return openDamageChecked(ctx, key, page.OpenStateBlob)
	}, nil
}

// OpenStateBlob implements backup.StateOpener. Plain bytes that do not match
// the size and the MD5 of the row of their version wrap
// backup.ErrLiveBlobDamaged, at the open and at each read. Sealed bytes that
// do not open wrap backup.ErrLiveBlobUnopened: damaged bytes and a wrong key
// both cause that, so a restore stops at it. Every other error keeps its own
// class.
func (o uncachedStateOpener) OpenStateBlob(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	return openDamageChecked(ctx, key, o.states.OpenStateBlob)
}

// openDamageChecked opens the blob under key with open, without the blob
// cache, and maps its errors as OpenStateBlob does.
func openDamageChecked(
	ctx context.Context, key blob.Key, open func(context.Context, blob.Key) (io.ReadCloser, error),
) (io.ReadCloser, error) {
	reader, err := open(blobcache.WithoutCache(ctx), key)
	if err != nil {
		return nil, fmt.Errorf("open state blob: %w", stateDamage(err))
	}

	return damageReader{ReadCloser: reader}, nil
}

// stateDamage wraps err with backup.ErrLiveBlobUnopened when err says that
// the sealed content does not open or that a key failed, and with
// backup.ErrLiveBlobDamaged when err says that the plain state does not match
// the size and the MD5 of its row. It returns any other error as it is.
func stateDamage(err error) error {
	switch {
	case errors.Is(err, workspace.ErrSealedContent), errors.Is(err, secret.ErrDecrypt):
		return fmt.Errorf("%w: %w", backup.ErrLiveBlobUnopened, err)
	case errors.Is(err, workspace.ErrStoredContentMismatch):
		return fmt.Errorf("%w: %w", backup.ErrLiveBlobDamaged, err)
	default:
		return err
	}
}

// damageReader maps the read errors of opened state with stateDamage.
type damageReader struct {
	io.ReadCloser
}

// Read returns the next plain bytes. io.EOF stays as it is.
func (r damageReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)

	switch err {
	case nil:
		return n, nil
	case io.EOF:
		return n, io.EOF
	}

	return n, stateDamage(err)
}
