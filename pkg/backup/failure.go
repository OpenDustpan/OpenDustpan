package backup

import (
	"errors"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/secret"
)

// FailureCause says why a backup failed. The list is fixed, so a metric can
// have it as a label.
type FailureCause string

// The causes of a failed backup.
const (
	// CauseStateUnreadable is a sealed OpenTofu state that the server cannot
	// open.
	CauseStateUnreadable FailureCause = "state-unreadable"
	// CauseBlobMissing is a blob that the data names and the blob store does
	// not hold.
	CauseBlobMissing FailureCause = "blob-missing"
	// CauseBlobDamaged is a blob whose bytes do not match the data.
	CauseBlobDamaged FailureCause = "blob-damaged"
	// CauseBlobStore is a blob store that does not give a blob.
	CauseBlobStore FailureCause = "blob-store"
	// CauseDataRemoved is a state whose row a person or the server removed after
	// the backup read the data.
	CauseDataRemoved FailureCause = "data-removed"
	// CauseDatabase is a read of the database that failed.
	CauseDatabase FailureCause = "database"
	// CauseTarget is a write to the backup target that failed.
	CauseTarget FailureCause = "target"
	// CauseRefused is data that breaks a rule of a backup, for example a limit.
	CauseRefused FailureCause = "refused"
	// CauseStopped is a backup whose operation ended with no end write.
	CauseStopped FailureCause = "stopped"
	// CauseOther is an error that the server does not know.
	CauseOther FailureCause = "other"
)

// FailureCauses returns each cause once, in the order of the guide.
func FailureCauses() []FailureCause {
	return []FailureCause{
		CauseStateUnreadable, CauseBlobMissing, CauseBlobDamaged, CauseBlobStore, CauseDataRemoved,
		CauseDatabase, CauseTarget, CauseRefused, CauseStopped, CauseOther,
	}
}

// ErrTargetStalled reports a backup target that took no data before the bound.
var ErrTargetStalled = errors.New("the backup target took no data; check the target, then start a new backup")

// unknownFailureText names only a known step. Never copy a step name from
// a damaged operation into the row or its audit entry.
func unknownFailureText(step string) string {
	where := ""
	if step == StepWrite || step == StepFinish {
		where = " in the " + step + " step"
	}
	return "the backup stopped" + where + " at an error that this text cannot show: read the log line of this backup in the server log"
}

// Failure is why a backup failed, in a form that a person, a log, a metric and
// an audit entry can all show. The text holds no text of a driver, no secret
// and no state content. Only this package makes one.
type Failure struct {
	cause FailureCause
	text  string
}

// StoppedFailure returns the failure of a backup whose operation ended with no
// end write.
func StoppedFailure() Failure {
	return Failure{cause: CauseStopped, text: EndedWithoutFinishText}
}

// Cause returns the cause.
func (f Failure) Cause() FailureCause { return f.cause }

// Text returns the text for a person.
func (f Failure) Text() string { return f.text }

// failureError carries the failure of a step next to the error of the step.
// The error is for the code and for the log. The text of the failure never
// comes from it.
type failureError struct {
	failure Failure
	err     error
}

func (e *failureError) Error() string { return e.err.Error() }

func (e *failureError) Unwrap() error { return e.err }

// failAt marks err as the failure cause with text. The caller builds text from
// its own words and from values that it checked, never from err: failAt adds
// the reason when err is an error that the server knows.
func failAt(cause FailureCause, err error, text string) error {
	if reason := knownReason(err); reason != "" {
		text += ": " + reason
	}

	return &failureError{failure: Failure{cause: cause, text: text}, err: err}
}

// blobText names a blob key in a text. The quotes escape a line break.
func blobText(before, key, after string) string {
	return fmt.Sprintf("%s %q%s", before, truncateKey(key), after)
}

// knownReason returns the text of the first known error in err, or an empty
// text. Each of them is a constant of this program, so it holds no text of a
// driver.
func knownReason(err error) string {
	for _, known := range []error{
		blob.ErrOutOfScope, blob.ErrNotFound, blob.ErrInvalidKey,
		secret.ErrKeyNotFound, secret.ErrKeyNotConfigured, secret.ErrDecrypt,
		installation.ErrUnavailable, ErrTooLarge, ErrFinishedElsewhere, errTableFileOpen,
		ErrConflictingBlob, ErrCorrupt, ErrTargetStalled,
	} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}

	return ""
}

// stateOwnerNamer is an error of the state opener that names the unit of the
// state.
type stateOwnerNamer interface {
	error
	// StateOwner names the kind, the name, the ID and the namespace of the unit,
	// with quoted names.
	StateOwner() string
}

// stateGoneNamer is an error of the state opener for a state whose row is not in
// the database any more.
type stateGoneNamer interface {
	error
	// StateGone names the state version, the workspace and the namespace by their
	// IDs, quoted.
	StateGone() string
}

// stateSourceError identifies a failure of the underlying blob read, as
// distinct from the opening of the sealed content.
type stateSourceError interface {
	error
	StateBlobReadFailed()
}

// failState marks err as a failed open or read of the sealed state of ref.
func failState(ref BlobRef, err error) error {
	// The export named the row, so a row that is missing now was removed after it.
	if gone, ok := errors.AsType[stateGoneNamer](err); ok {
		return &failureError{failure: Failure{
			cause: CauseDataRemoved,
			text: "the " + gone.StateGone() + " was removed while the backup ran, for example by a purge: " +
				"start the backup again",
		}, err: err}
	}

	owner := "a workspace that the server does not find"
	if named, ok := errors.AsType[stateOwnerNamer](err); ok {
		owner = named.StateOwner()
	}

	if _, failed := errors.AsType[stateSourceError](err); failed && !sourceMissing(err) {
		return failAt(
			CauseBlobStore,
			err,
			blobText("the backup cannot read the state of "+owner+", blob", ref.Key, " from the blob store"),
		)
	}

	return failAt(
		CauseStateUnreadable,
		err,
		blobText("the backup cannot open the state of "+owner+", blob", ref.Key, ""),
	)
}

// readFailure marks err as a failed read of the live blob of ref.
func readFailure(ref BlobRef, err error) error {
	return failAt(CauseBlobStore, err, blobText("the backup cannot read the blob", ref.Key, " from the blob store"))
}

// exportFailure returns the error of an export. A table file that the target
// refused is a failure of the target. Any other error is a failed read of the
// database.
func exportFailure(files []*targetWriter, err error) error {
	if marked, ok := errors.AsType[*failureError](err); ok && marked != nil {
		return err
	}

	if refused, ok := refusedFailure(err); ok {
		return &failureError{failure: refused, err: err}
	}

	for _, file := range files {
		if marked, ok := errors.AsType[*failureError](file.closeErr); ok && marked != nil {
			return &failureError{failure: marked.failure, err: err}
		}
	}

	return failAt(CauseDatabase, err, "the backup cannot read the tables of the database")
}

// failureOf returns the failure of err. An error that no step marked and that
// is not a refusal of this package has the cause other and the name of the step.
func failureOf(step string, err error) Failure {
	if damage, ok := errors.AsType[*liveDamageError](err); ok && damage != nil {
		return damageFailure(damage, registryFileOf(err))
	}

	if marked, ok := errors.AsType[*failureError](err); ok && marked != nil {
		failure := marked.failure
		failure.text = registryFileOf(err) + failure.text

		return failure
	}

	if refused, ok := refusedFailure(err); ok {
		return refused
	}

	if stuck, ok := errors.AsType[durable.StuckStepError](err); ok {
		return Failure{cause: CauseStopped, text: stuck.Error()}
	}

	if errors.Is(err, ErrFinishedElsewhere) {
		return Failure{cause: CauseTarget, text: ErrFinishedElsewhere.Error()}
	}

	if missing, ok := missingObjectText(err); ok {
		return Failure{cause: CauseTarget, text: missing}
	}

	return Failure{cause: CauseOther, text: unknownFailureText(step)}
}

// refusedFailure returns the failure of err when err is a refusal of the data by
// a rule of a backup. Each of these errors holds only numbers and quoted names.
func refusedFailure(err error) (Failure, bool) {
	if limit, ok := errors.AsType[*TooManyUnverifiedError](err); ok && limit != nil {
		return Failure{cause: CauseRefused, text: limit.Error()}, true
	}

	if limit, ok := errors.AsType[*RegistryFilesTooLargeError](err); ok && limit != nil {
		return Failure{cause: CauseRefused, text: limit.Error()}, true
	}

	if row, ok := errors.AsType[*RegistryFileRowError](err); ok && row != nil {
		return Failure{cause: CauseRefused, text: row.Error()}, true
	}

	return Failure{cause: "", text: ""}, false
}

// RegistryFileRowError refuses a published registry release whose row does not
// name one of its files completely. A restored registry with such a release
// breaks installs with no clear cause, so the backup stops.
type RegistryFileRowError struct {
	// Release and Version name the release.
	Release, Version string
	// SHA256 is the hash of the file, as the row holds it.
	SHA256 string
	// Problem says what is wrong. It is a constant of the caller.
	Problem string
}

// Error names the release, the version and the file. The quotes escape a line
// break.
func (e *RegistryFileRowError) Error() string {
	return fmt.Sprintf(
		"registry file %q of release %q version %q: %s",
		truncateKey(e.SHA256),
		e.Release,
		e.Version,
		e.Problem,
	)
}

// Unwrap returns ErrCorrupt.
func (*RegistryFileRowError) Unwrap() error { return ErrCorrupt }

// damageFailure returns the failure of a live blob that is missing or damaged.
// A sealed state that does not open names its unit.
func damageFailure(damage *liveDamageError, prefix string) Failure {
	missing := damage.entry.State == DamageMissing

	marked, ok := errors.AsType[*failureError](damage.cause)
	if ok && marked != nil && marked.failure.cause == CauseDataRemoved {
		return marked.failure
	}

	if ok && marked != nil && marked.failure.cause == CauseStateUnreadable {
		if missing {
			return Failure{cause: CauseBlobMissing, text: marked.failure.text}
		}

		return marked.failure
	}

	if missing {
		return Failure{
			cause: CauseBlobMissing,
			text: prefix + blobText(
				"the data names the blob",
				damage.entry.Key,
				" and the blob store does not hold it",
			),
		}
	}

	return Failure{
		cause: CauseBlobDamaged,
		text: prefix + blobText("the blob", damage.entry.Key, " does not match the data: ") +
			string(damage.entry.Reason) + ": " + ErrCorrupt.Error(),
	}
}

// endedFailedError is the ErrFailed of a backup whose row ended as failed, with
// the text of the row.
type endedFailedError struct {
	text string
}

func (e *endedFailedError) Error() string { return ErrFailed.Error() + ": " + e.text }

func (e *endedFailedError) Unwrap() error { return ErrFailed }

// ErrPreBackupFailed reports a restore that stopped because its backup of the
// live data failed. The restore had changed nothing in the live data then.
var ErrPreBackupFailed = errors.New("the restore stopped at its backup of the live data")

// preBackupError is ErrPreBackupFailed with the text of the row of the backup.
// Only the pre-backup step makes one. That step runs before the first change of
// the live data, so its text can say that the live data did not change.
type preBackupError struct {
	err  error
	text string
}

func (e *preBackupError) Error() string { return ErrPreBackupFailed.Error() + ": " + e.err.Error() }

func (e *preBackupError) Unwrap() []error { return []error{ErrPreBackupFailed, e.err} }

// restoreText returns the text for the row of the restore.
func (e *preBackupError) restoreText() string {
	return ErrPreBackupFailed.Error() + ": " + strings.TrimSuffix(e.text, ".") + ". The live data did not change."
}

// preBackupFailure marks err, the end of the backup before a restore, when that
// backup ended as failed. Any other error returns unchanged.
func preBackupFailure(err error) error {
	ended, ok := errors.AsType[*endedFailedError](err)
	if !ok || ended == nil {
		return err
	}

	return &preBackupError{err: err, text: ended.text}
}

// registryFileError names the release and the version of a registry file that
// a step could not copy.
type registryFileError struct {
	entry RegistryFileEntry
	err   error
}

func (e *registryFileError) Error() string { return e.prefix() + e.err.Error() }

func (e *registryFileError) Unwrap() error { return e.err }

func (e *registryFileError) prefix() string {
	return fmt.Sprintf("registry file of release %q version %q: ", e.entry.Release, e.entry.Version)
}

// registryFileOf returns the words that name the registry file of err, or an
// empty text for any other blob.
func registryFileOf(err error) string {
	if file, ok := errors.AsType[*registryFileError](err); ok && file != nil {
		return file.prefix()
	}

	return ""
}
