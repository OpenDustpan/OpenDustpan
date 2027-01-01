package backup

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
)

// tempKeyPrefix is the first segment of the temporary blob keys of a
// restore: restore-tmp/<restore id>/<claim token>/<blob key>. No sweep, no
// backup and no unit directory lists it.
const tempKeyPrefix = "restore-tmp"

// ErrLiveBlobDeletes reports that a blob deleter holds a live lease: the
// after-apply step waits for zero live leases before it checks the named
// blobs. The durable runner releases the claim and runs the step again, and
// the wait counts no attempt. A failed read of the leases fails the step:
// it cannot tell whether a deleter is in flight.
var ErrLiveBlobDeletes = errors.New("blob deletes are in flight")

// restoreCopyConcurrency is the count of blobs that one restore copies at the
// same time.
const restoreCopyConcurrency = 8

// restoreInput is the input of a restore operation: the request, with the
// pre-backup ID that Start minted.
type restoreInput struct {
	ID               RestoreID `json:"id"`
	BackupID         ID        `json:"backupID"`
	PreBackupID      ID        `json:"preBackupID"`
	CheckOnly        bool      `json:"checkOnly"`
	Force            bool      `json:"force"`
	RequestedBy      string    `json:"requestedBy"`
	KeepAccessTables bool      `json:"keepAccessTables"`
}

// readRestoreInput decodes and checks the input of a restore operation. An
// input that fails is permanent: no retry changes it.
func readRestoreInput(op durable.Operation) (restoreInput, error) {
	var in restoreInput

	decoder := json.NewDecoder(bytes.NewReader(op.Input))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&in); err != nil {
		return restoreInput{}, durable.Permanent(fmt.Errorf("decode restore input: %w", ErrCorrupt))
	}

	// Defense in depth: Start checks each ID before it stores the input;
	// these checks stay so that an input from another writer or another
	// version never reaches a key, a schema or a path.
	if _, err := ParseRestoreID(in.ID.String()); err != nil {
		return restoreInput{}, durable.Permanent(err)
	}

	if op.Key != RestoreOperationKey(in.ID) {
		return restoreInput{}, durable.Permanent(fmt.Errorf("restore input of %s under key %q: %w", in.ID, op.Key,
			ErrCorrupt))
	}

	for _, id := range []ID{in.BackupID, in.PreBackupID} {
		if _, err := ParseID(id.String()); err != nil {
			return restoreInput{}, durable.Permanent(err)
		}
	}

	return in, nil
}

// stageResult is the result of the stage step: the staging area, the pinned
// manifest, the wrapper IDs that the staged records name, the live
// installation kind and the dev data report with its warnings.
//
// Records is nil when the result does not have the field: the stage ran on a
// server that did not read the IDs of the records. recordIDs refuses it. Listed
// is what such a server stored, the IDs of the manifest. No code reads its
// value; the field stays so that the steps after the swap decode the result.
type stageResult struct {
	Area    string            `json:"area"`
	SQLSize int64             `json:"sqlSize"`
	SQLSHA  string            `json:"sqlSha256"`
	Schema  int               `json:"schemaVersion"`
	Dialect Dialect           `json:"dialect"`
	Kind    installation.Kind `json:"kind"`
	Records []string          `json:"recordWrapperIDs"`
	Listed  []string          `json:"wrapperIDs,omitempty"`
	Digest  string            `json:"manifestSha256"`
	Live    installation.Kind `json:"liveKind"`
	Report  DevStripReport    `json:"report"`
}

// errNoRecordIDs reports a restore whose stage ran on a server that did not read
// the key-encryption keys of the staged records.
var errNoRecordIDs = errors.New("an earlier version of the server staged this restore and did not check the " +
	"key-encryption key of each record: the live data did not change, run opendustpan restore again")

// recordIDs returns the wrapper IDs that the staged records name. It returns
// errNoRecordIDs for a result without them: no list is not an empty list.
func (r stageResult) recordIDs() ([]string, error) {
	if r.Records == nil {
		return nil, errNoRecordIDs
	}

	return r.Records, nil
}

// pinned returns the pinned manifest of r. A checksum that does not decode
// pins nothing that a manifest can match, so the repin fails closed.
func (r stageResult) pinned() pinnedManifest {
	sum, err := hex.DecodeString(r.SQLSHA)
	if err != nil {
		sum = nil
	}

	return pinnedManifest{
		sqlSize: r.SQLSize, sqlSHA: string(sum), schema: r.Schema, dialect: r.Dialect, kind: r.Kind,
		digest: r.Digest,
	}
}

// stageResultOf returns the stage result of op. A result that does not
// decode is permanent.
func stageResultOf(op durable.Operation) (stageResult, StagingArea, error) {
	rec, ok := op.Step(RestoreStepStage)
	if !ok {
		return stageResult{}, StagingArea{}, durable.Permanent(fmt.Errorf("restore has no stage result: %w",
			ErrCorrupt))
	}

	var out stageResult

	decoder := json.NewDecoder(bytes.NewReader(rec.Result))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&out); err != nil {
		return stageResult{}, StagingArea{}, durable.Permanent(fmt.Errorf("decode the stage result: %w", ErrCorrupt))
	}

	area, err := ParseStagingArea(out.Area)
	if err != nil {
		return stageResult{}, StagingArea{}, durable.Permanent(err)
	}

	return out, area, nil
}

// restoreStepFunc is the body of one restore step, with the decoded input.
type restoreStepFunc func(ctx context.Context, sc durable.StepContext, in restoreInput) ([]byte, error)

// steps returns the steps of the restore operation, in order.
func (s *RestoreService) steps() []durable.Step {
	bodies := map[string]restoreStepFunc{
		RestoreStepStage:            s.stepStage,
		RestoreStepCheck:            s.stepCheck,
		RestoreStepEnterMaintenance: s.stepEnter,
		RestoreStepPreBackup:        s.stepPreBackup,
		RestoreStepCopyBlobs:        s.stepCopyBlobs,
		RestoreStepSwap:             s.stepSwap,
		RestoreStepAfterApply:       s.stepAfterApply,
		RestoreStepLeaveMaintenance: s.stepLeave,
		RestoreStepCleanup:          s.stepCleanup,
		RestoreStepFinish:           s.stepFinish,
	}

	out := make([]durable.Step, 0, len(bodies)+restoreRecordCount)

	for _, name := range RestoreSteps() {
		out = append(out, durable.Step{Name: name, Run: s.guarded(bodies[name])})
	}

	return append(out, durable.RecordOnly(restoreRecordFailure))
}

// guarded runs body with the decoded input and maps its error. A stop of
// the claim or of the context returns as it is, so the runner stops the
// attempt. A domain write that finds its step recorded is done. An error that
// no retry can fix, and a failure on the last attempt, ends the restore failed.
func (s *RestoreService) guarded(body restoreStepFunc) durable.StepFunc {
	return func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
		in, err := readRestoreInput(sc.Operation)
		if err != nil {
			return nil, err
		}

		// A worker decided that the restore failed after its swap, and
		// stopped before it ended the row. No recorded step can make this
		// restore succeed.
		if failure, failed := recordedRestoreFailure(sc.Operation); failed {
			return nil, s.endFailed(ctx, sc, in, failure)
		}

		out, err := body(ctx, sc, in)

		switch {
		case err == nil:
			return out, nil
		case ctx.Err() != nil, errors.Is(err, durable.ErrClaimLost), errors.Is(err, durable.ErrCanceled):
			return nil, err
		case errors.Is(err, durable.ErrStepDone):
			// A takeover or a retry found the domain write of this step
			// committed. The runner reads the stored result.
			return nil, nil
		case restoreEnds(ctx, sc.Operation, err):
			return nil, s.endFailed(ctx, sc, in, err)
		default:
			// The runner tries the step again. For a deferred error it releases
			// the claim without counting a failure.
			return nil, err
		}
	}
}

// restoreEnds reports whether err, the error of a step of op, ends the restore
// failed: no retry can fix it, or this is the last attempt. A stop of the claim
// or of the context, a step that is done and a deferred error do not end it. The
// guard of the steps and a step that cleans up at the end of the restore both
// ask it, so that they agree.
func restoreEnds(ctx context.Context, op durable.Operation, err error) bool {
	if ctx.Err() != nil || errors.Is(err, durable.ErrClaimLost) || errors.Is(err, durable.ErrCanceled) ||
		errors.Is(err, durable.ErrStepDone) || deferredRestoreError(err) {
		return false
	}

	return permanentRestoreError(err) || op.Failures+1 >= durable.DefaultMaxAttempts
}

// ErrRestoreDataNotChecked reports a restore that stopped after its swap and
// before the end of the check of the restored data: the restored data is live,
// and nothing checked it.
var ErrRestoreDataNotChecked = errors.New("the restored data is live, but it is not checked")

// ErrRestoredDataLive reports a restore that stopped after the check of the
// restored data and before its last steps ended: the restored data is live and
// checked, so a new restore gives nothing more.
var ErrRestoredDataLive = errors.New("the restored data is live and checked, but the last steps of the restore " +
	"did not end")

// liveDataError returns what a restore of op that stops now leaves as the live
// data: ErrRestoreDataNotChecked or ErrRestoredDataLive after the swap, and nil
// before it.
func liveDataError(op durable.Operation) error {
	if _, swapped := op.Step(RestoreStepSwap); !swapped {
		return nil
	}

	if _, checked := op.Step(RestoreStepAfterApply); !checked {
		return ErrRestoreDataNotChecked
	}

	return ErrRestoredDataLive
}

// StoppedRestoreEnd returns the error text and the report of the row of a
// restore whose operation op ended with no end write, for FailEndedRestores.
// After the swap both name the live data, so that the row does not tell the
// operator to start the restore again. The report then also has the jobs and
// the runners that the swap changed. It is nil when the text has no error code.
func StoppedRestoreEnd(op durable.Operation) (string, *DevStripReport) {
	text, ended, err := EndedRestoreText(op)
	if err != nil || !ended {
		return RestoreStoppedText, nil
	}

	if in, inputErr := readRestoreInput(op); inputErr == nil && in.CheckOnly {
		return text, nil
	}

	if _, swapped := op.Step(RestoreStepSwap); !swapped {
		return text, nil
	}

	// Older servers also recorded after-apply on a failed check when they
	// wrote the audit entries. Only a result of a successful check or the
	// next step proves that the check passed.
	live := ErrRestoreDataNotChecked
	if checkedRestore(op) {
		live = ErrRestoredDataLive
		text = live.Error()
	}

	report := refusedReport(op, live, restoreErrorCode(live))
	// A swap record that does not decode does not stop the end of the row.
	if changed, swapErr := withSwapChanges(*report, op); swapErr == nil {
		report = &changed
	}

	return text, report
}

// checkedRestore reports whether a restore with no end write has a record
// that proves that the check of the blobs passed. After the last attempt to
// append the entries, the check can have passed even when the append failed.
func checkedRestore(op durable.Operation) bool {
	if _, left := op.Step(RestoreStepLeaveMaintenance); left {
		return true
	}

	step, ok := op.Step(RestoreStepAfterApply)

	return ok && (bytes.Equal(step.Result, encodeAfterApply(afterApplyResult{AuditFailed: false})) ||
		bytes.Equal(step.Result, encodeAfterApply(afterApplyResult{AuditFailed: true})))
}

// endStuck ends the restore of sc because one of its steps did not end. It
// takes the path of every restore that fails, so a restore after its swap
// follows the rule of that path and never ends succeeded. After the swap, the
// cause also says whether the live data is checked.
func (s *RestoreService) endStuck(ctx context.Context, sc durable.StepContext, cause error) error {
	in, err := readRestoreInput(sc.Operation)
	if err != nil {
		return err
	}

	if live := liveDataError(sc.Operation); live != nil && !in.CheckOnly {
		cause = fmt.Errorf("%w: %w", live, cause)
	}

	return s.endFailed(ctx, sc, in, cause)
}

// stuckRestoreText returns the stored text of a restore whose step did not
// end. It holds the fixed texts and the name of a step of the restore only.
func stuckRestoreText(err error) (string, bool) {
	stuck, ok := errors.AsType[durable.StuckStepError](err)
	if !ok {
		return "", false
	}

	for _, live := range []error{ErrRestoreDataNotChecked, ErrRestoredDataLive} {
		if errors.Is(err, live) {
			return live.Error() + ": " + stuck.Error(), true
		}
	}

	return stuck.Error(), true
}

// deferredRestoreError keeps the step guard and the runner in agreement.
// Waiting for blob deletes or a lock on the old data can outlast the retry
// budget, and so can a database that cannot be reached. The runner backs off
// and resumes the same step after each wait.
func deferredRestoreError(err error) bool {
	return errors.Is(err, ErrLiveBlobDeletes) || errors.Is(err, ErrRestoreBusy) ||
		errors.Is(err, namespace.ErrUnreachable)
}

// permanentRestoreError reports whether err is a failure that no retry of
// the step can fix: the backup, the request or the live data refuse the
// restore.
func permanentRestoreError(err error) bool {
	if missing, ok := errors.AsType[*MissingObjectError](err); ok && missing != nil {
		return true
	}

	if unbacked, ok := errors.AsType[*BlobsNotBackedError](err); ok && unbacked != nil {
		return true
	}

	for _, sentinel := range []error{
		ErrCorrupt, ErrSchemaMismatch, ErrSchemaBeforeBaseline, ErrNotFound, ErrInvalidID, ErrFailed,
		ErrCleanupDeferralLimit, ErrSwapRollbackLimit, ErrLiveDatabaseWide, ErrLiveDatabaseLinked,
		ErrMaintenanceEnded,
		ErrDevBackupRefused, ErrDevStripIncomplete, ErrRestoreAccessMismatch, ErrManifestKindInvalid,
		ErrInvalidRestoreID, ErrKeyUnchecked, ErrPreBackupForeign, ErrPreBackupNotRun, maintenance.ErrActiveWork,
		principal.ErrNoWorkingBreakGlass, principal.ErrBreakGlassPassword, secret.ErrKeyNotConfigured,
		secret.ErrWrapperMismatch, secret.ErrDecrypt, errNoRecordIDs,
	} {
		if errors.Is(err, sentinel) {
			return true
		}
	}

	return false
}

// endFailed ends the restore of sc failed with the stable text of cause and
// leaves the maintenance mode that it entered, unless the server holds it or the
// restored data did not pass its checks. The end and the audit entries of the restore are one write, so a
// database gap leaves both or none, and the next claim runs the failed step
// again. The write records durable.StepFailed and no step of the restore. The
// staging areas go after the end. It returns the error that ends the
// operation: cause as a permanent error, or the error of the write when the
// claim is lost or the operation is canceled, which the runner reads as a
// stop.
func (s *RestoreService) endFailed(ctx context.Context, sc durable.StepContext, in restoreInput, cause error) error {
	held, err := s.maintenance.Held(ctx)
	if err != nil {
		// A hold that cannot be read keeps maintenance mode: fail closed.
		held = true
	}

	var (
		text      string
		swap      swapState
		finishErr error
	)

	for range 2 {
		swap, err = s.prepareFailure(ctx, &sc, in, cause)
		if err != nil {
			return err
		}

		text, finishErr = s.finishFailed(ctx, sc, in, failedRestore{cause: cause, swap: swap, leave: !held})
		// If the swap committed after the read, the store wrote nothing.
		// A second read sees the swap.
		if !errors.Is(finishErr, ErrRestoreLiveChanged) {
			break
		}
	}

	switch {
	case finishErr == nil, errors.Is(finishErr, durable.ErrStepDone), errors.Is(finishErr, ErrRestoreNotRunning):
		s.cleanAfterFailure(ctx, sc, in)

		s.logRestore(ctx, restoreOutcome{
			id: in.ID, req: in.request(), state: RestoreFailed, errText: text,
			full: cause, access: accessModeText(sc.Operation),
		})

		return durable.Permanent(cause)
	case errors.Is(finishErr, durable.ErrClaimLost), errors.Is(finishErr, durable.ErrCanceled):
		return finishErr
	case retriesEnd(sc.Operation, finishErr):
		// The runner counts this failure, and the next claim runs the failed
		// step again.
		return fmt.Errorf("mark restore %s failed (%s): %w", in.ID, text, finishErr)
	default:
		// deferredRestoreError matches the error of an end write that could
		// not reach the database, so the runner gives the attempt back.
		return durable.Permanent(errors.Join(cause, fmt.Errorf("mark restore %s failed: %w", in.ID, finishErr)))
	}
}

// retriesEnd reports whether a later attempt of op writes the end that failed
// with err: a database that is slow or full can take it then. At the last
// attempt it is false, because no later claim comes.
func retriesEnd(op durable.Operation, err error) bool {
	return errors.Is(err, namespace.ErrUnavailable) && !errors.Is(err, namespace.ErrUnreachable) &&
		op.Failures+1 < durable.DefaultMaxAttempts
}

// failureAudit holds what the end of a failed restore must say about the
// failure and the state of the data, including an unknown swap outcome.
type failureAudit struct {
	reason endReason
	swap   swapState
}

// writeFailedEnd writes end with the audit entries of the restore, in one
// write. When the entries cannot be built or the store refuses an invalid
// entry, it writes the end without the entries so that a lost entry does not
// keep the restore open. It does the same at the last attempt when the
// database is slow or full. After the swap, the report names the loss too.
func (s *RestoreService) writeFailedEnd(
	ctx context.Context, sc durable.StepContext, in restoreInput, end RestoreEnd, event failureAudit,
) error {
	fence := sc.Operation.Claim.Step(durable.StepFailed)
	swapped := event.swap == swapDone

	entries, err := s.failureEntries(ctx, sc.Operation, in, event.reason, event.swap)
	if err == nil {
		end.Audit = entries
		_, err = s.live.FinishRestore(ctx, fence, end)
		// An unknown failure of the end is no proof that an audit entry
		// failed. Let the sweep end an unfinished row with its audit log.
		if !errors.Is(err, namespace.ErrUnavailable) && !errors.Is(err, audit.ErrInvalidEntry) &&
			!errors.Is(err, audit.ErrInvalidReason) {
			return err
		}
	}

	for _, final := range []error{
		durable.ErrStepDone, durable.ErrClaimLost, durable.ErrCanceled, ErrRestoreNotRunning,
		ErrRestoreLiveChanged, namespace.ErrUnreachable,
	} {
		if errors.Is(err, final) {
			return err
		}
	}

	if err == nil || retriesEnd(sc.Operation, err) {
		return err
	}

	s.logger.ErrorContext(ctx, "audit append failed", slog.String("restore_id", in.ID.String()))

	end.Audit = nil

	if swapped {
		end.DevReport = auditLostReport(sc.Operation, end.DevReport)
	}

	if _, err := s.live.FinishRestore(ctx, fence, end); err != nil {
		return fmt.Errorf("finish restore %s without its audit entries: %w", in.ID, err)
	}

	return nil
}

// prepareFailure records a failure before the audit or cleanup, including
// when a swap committed but its answer was lost. A new holder must see the
// failure. It updates the steps of sc with the record of the swap.
func (s *RestoreService) prepareFailure(
	ctx context.Context, sc *durable.StepContext, in restoreInput, cause error,
) (swapState, error) {
	op, swap := s.readSwap(ctx, sc.Operation, in)
	sc.Operation = op

	if _, recorded := op.Step(restoreRecordFailure); swap != swapDone || recorded {
		return swap, nil
	}

	failure := &restoreFailureError{Text: failedRestoreText(op, in, swap, cause), Code: restoreErrorCode(cause)}

	return swap, s.recordFailure(ctx, *sc, failure)
}

// failedRestore holds the cause, the state of the swap and whether the
// server permits the restore to leave maintenance mode.
type failedRestore struct {
	cause error
	swap  swapState
	leave bool
}

// finishFailed writes the end of the restore in that cause failed: the audit
// entries and the row in one transaction. It returns the error text
// of the row and the error of the write. The error
// is ErrRestoreLiveChanged when the text says that the live data did not change
// and the store holds a record of the swap.
func (s *RestoreService) finishFailed(
	ctx context.Context, sc durable.StepContext, in restoreInput, failure failedRestore,
) (string, error) {
	op, swap, cause := sc.Operation, failure.swap, failure.cause

	end := RestoreEnd{
		ID: in.ID, State: RestoreFailed, Error: failedRestoreText(op, in, swap, cause), EndedAt: s.now().UTC(),
		DevReport: nil, LeaveMaintenance: failure.leave, Audit: nil,
		// A check records its swap step and changes no data.
		LiveUnchanged: swap == swapNotDone && !in.CheckOnly,
	}

	if code := restoreErrorCode(cause); code != "" || swap == swapDone {
		end.DevReport = refusedReport(op, cause, code)
	}

	if swap == swapDone {
		s.addSwapChanges(ctx, op, in, &end)
	}

	reason := endReasonOf(cause)
	if reason.text != "" && !reason.denied {
		text := end.Error
		if swap == swapDone && !checkedRestore(op) {
			text += "; " + UncheckedRestoreMessage
		}

		reason.text = shortReason(text)
	}

	return end.Error, s.writeFailedEnd(ctx, sc, in, end, failureAudit{reason: reason, swap: swap})
}

// swapState says what is known about the swap of a restore that fails. The
// zero value is swapUnknown, so a caller that forgets to set it does not say
// that the live data stayed as it was.
type swapState int

const (
	// swapUnknown is a swap that can have committed: it gave an error, and the
	// read of the operation after it failed too.
	swapUnknown swapState = iota
	// swapNotDone is a restore that did not change the live data.
	swapNotDone
	// swapDone is a restore whose data is live.
	swapDone
)

// readSwap returns op with the steps that the store holds now, and what is
// known about the swap. A swap can commit and still give an error, when the
// answer of the database is lost. Then op has no swap record and the store has
// one. So a restore that could have swapped reads its operation again before
// it says that the live data did not change.
//
// Only the step that runs now can have a record that op does not hold: the
// claim read the other ones. So a restore whose copy step has no record never
// started the swap, and it needs no read.
//
// The read takes no lock, so a swap whose commit still runs can end after it.
// FinishRestore reads the record again under the lock and refuses an end that
// disagrees with it.
func (s *RestoreService) readSwap(
	ctx context.Context, op durable.Operation, in restoreInput,
) (durable.Operation, swapState) {
	// A check changes no data, but it records each step too.
	if in.CheckOnly {
		return op, swapNotDone
	}

	if _, swapped := op.Step(RestoreStepSwap); swapped {
		return op, swapDone
	}

	if _, copied := op.Step(RestoreStepCopyBlobs); !copied {
		return op, swapNotDone
	}

	stored, err := s.operations.Get(ctx, op.ID)
	if err != nil {
		s.logger.ErrorContext(ctx, "the swap of a failed restore could not be read",
			slog.String("restore_id", in.ID.String()), slog.String("error", durable.ErrorClass(err)))

		return op, swapUnknown
	}

	op.Steps = stored.Steps

	if _, swapped := op.Step(RestoreStepSwap); swapped {
		return op, swapDone
	}

	return op, swapNotDone
}

// failedAuditObject names a restore that failed and has no swap record, for its
// audit entry.
func failedAuditObject(in restoreInput, swap swapState) string {
	if swap == swapNotDone {
		return endBeforeSwapAuditObject(in, restoreEndFailed)
	}

	return "restore " + in.ID.String() + " of backup " + in.BackupID.String() +
		" failed at the swap: " + UnknownSwapText + "."
}

// failedRestoreText returns the error text of the restore in of op that cause
// ended. The record of the steps chooses the text, not the error: every
// failure between the swap and the end of the check of the blobs says that the
// database is restored.
func failedRestoreText(op durable.Operation, in restoreInput, swap swapState, cause error) string {
	if failure, ok := errors.AsType[*restoreFailureError](cause); ok && failure != nil {
		return failure.Text
	}

	if swap == swapUnknown {
		return unknownSwapErrorText(in.PreBackupID, cause)
	}

	_, checked := op.Step(RestoreStepAfterApply)

	if swap == swapDone && !checked {
		// A stuck step already names the live data. The unchecked row adds
		// recovery instructions, so do not tell the operator to repeat it.
		if text, stuck := stuckRestoreText(cause); stuck {
			return text
		}

		return AfterSwapErrorText(in.BackupID, in.PreBackupID, cause)
	}

	return stableRestoreText(cause)
}

// refusedReport returns the final report of a restore of op that a refusal
// with code stopped: the report of the stage step, with code and, for a stop
// at the live blobs, the findings of the backup before the restore.
func refusedReport(op durable.Operation, cause error, code RestoreErrorCode) *DevStripReport {
	report := emptyDevReport()
	if st, _, err := stageResultOf(op); err == nil {
		report = st.Report
	}

	report.ErrorCode = code

	if refused, ok := errors.AsType[*LiveBlobsError](cause); ok && refused != nil {
		found := refused.Findings
		found.Keys = slices.Clone(found.Keys)
		report.PreBackupFound = &found
	}

	return &report
}

// failureEntries returns the audit entries of the restore of op, which fails.
// After the swap they are the entries of the after-apply step, because the
// swap replaced the audit log. When that step wrote them, they are the entry of
// the end if the end has a reason, and none without one. Before the swap they
// are the audit events of the restore and the entry of its end. The entry of
// the end holds reason.
func (s *RestoreService) failureEntries(
	ctx context.Context, op durable.Operation, in restoreInput, reason endReason, swap swapState,
) ([]audit.Entry, error) {
	if swap != swapDone {
		return s.endEntries(ctx, in, failedAuditObject(in, swap), reason)
	}

	if _, done := op.Step(RestoreStepAfterApply); !done {
		entries, err := s.afterApplyEntries(ctx, op, in, swappedFailed)
		if err != nil {
			return nil, err
		}

		// The entry of the end is the first one.
		reason.set(&entries[0])

		return entries, nil
	}

	if reason.text == "" {
		return nil, nil
	}

	last := s.restoreAuditEntry(in, s.restoreAuditObject(in, swappedFailed, accessModeText(op)))
	last.Outcome = audit.OutcomeFailure
	reason.set(&last)

	return []audit.Entry{last}, nil
}

// auditLostReport returns the report of the end with the warning
// audit-append-failed, so that the end keeps its error code. Without a report of
// the end, it uses the report of the stage step of op.
func auditLostReport(op durable.Operation, ended *DevStripReport) *DevStripReport {
	report := emptyDevReport()
	if ended != nil {
		report = *ended
	} else if st, _, err := stageResultOf(op); err == nil {
		report = st.Report
	}

	report.Warnings = append(slices.Clone(report.Warnings), WarnAuditAppendFailed)

	return &report
}

// addSwapChanges adds to end what the swap of op purged and redacted again,
// what it did with the signing keys of the OIDC issuer, what it changed in the
// jobs, the runners, the join tokens and the notifications, and what it did
// with the retracted profile revisions, for a restore that fails after its
// swap: the restored data is live, so an operator must see what is gone and
// which runners are active again. A swap record that does not decode does not
// stop the end of the restore.
func (s *RestoreService) addSwapChanges(
	ctx context.Context, op durable.Operation, in restoreInput, end *RestoreEnd,
) {
	report := emptyDevReport()

	if end.DevReport != nil {
		report = *end.DevReport
	} else if st, _, err := stageResultOf(op); err == nil {
		report = st.Report
	}

	report, err := withSwapChanges(report, op)
	if err != nil {
		s.logger.ErrorContext(ctx, "the swap changes of a failed restore could not be read",
			slog.String("restore_id", in.ID.String()), slog.String("error", durable.ErrorClass(err)))

		return
	}

	if report.Jobs != nil || report.Runners != nil || report.Shreds != nil || report.IssuerKeys != nil ||
		report.Notifications != nil || report.Retractions != nil || len(report.HeldUnits) > 0 {
		end.DevReport = &report
	}
}

// swappedEnd says how a restore that swapped ended, for its audit entry.
type swappedEnd string

const (
	// swappedFinished is a restore that ran its after-apply step.
	swappedFinished swappedEnd = "finished"
	// swappedFailed is a restore that failed or stopped after its swap.
	swappedFailed swappedEnd = "failed"
)

// Values of the end of a restore before its swap, for its audit entry.
const (
	// restoreEndFailed is a restore that a failure stopped before its swap.
	restoreEndFailed = "failed"
	// restoreEndCanceled is a restore that a cancel stopped before its swap.
	restoreEndCanceled = "canceled"
	// restoreEndStopped is a restore that stopped before its swap with no
	// end write and no cancel.
	restoreEndStopped = "stopped"
)

// appendEvents writes the entries of endEntries into the audit log of the
// installation, for a restore that a sweep marked failed before its swap. A
// lost entry does not change the end: the log line keeps the record.
func (s *RestoreService) appendEvents(ctx context.Context, in restoreInput, end string) {
	store, ok := s.live.(serverAuditAppender)
	if !ok {
		return
	}

	entries, err := s.endEntries(ctx, in, endBeforeSwapAuditObject(in, end), endReason{text: "", denied: false})
	if err != nil {
		s.logger.ErrorContext(ctx, "audit events of a restore were not read", slog.String("restore_id", in.ID.String()))

		return
	}

	for i := range entries {
		if _, err := store.AppendServer(ctx, entries[i]); err != nil {
			s.logger.ErrorContext(ctx, "audit append failed", slog.String("restore_id", in.ID.String()))
		}
	}
}

// endEntries returns the audit entries of a restore that ended before its
// swap, when the audit log is still the one from before the restore: the
// entries of its audit events, then the entry of the end, with the outcome
// failure, which says how the restore ended and what is known about the swap.
//
// reason is the reason of the end entry. It is empty, except for a restore
// that a rule refused: the entry then says denied and names the rule.
func (s *RestoreService) endEntries(
	ctx context.Context, in restoreInput, object string, reason endReason,
) ([]audit.Entry, error) {
	events, err := s.live.RestoreEvents(ctx, in.ID)
	if err != nil {
		return nil, fmt.Errorf("read the audit events of restore %s: %w", in.ID, err)
	}

	entries := make([]audit.Entry, 0, len(events)+1)
	for _, object := range events {
		entries = append(entries, s.restoreAuditEntry(in, object))
	}

	last := s.restoreAuditEntry(in, object)
	last.Outcome = audit.OutcomeFailure

	reason.set(&last)

	return append(entries, last), nil
}

// endReason is the reason of the entry of the end of a restore that failed.
type endReason struct {
	// text is the reason, or empty when the entry has none.
	text string
	// denied says that a rule refused the backup. The outcome is then denied,
	// and failure in any other case.
	denied bool
}

// set puts the reason into e, the entry of the end.
func (r endReason) set(e *audit.Entry) {
	e.Reason = r.text

	if r.denied {
		e.Outcome = audit.OutcomeDenied
	}
}

// refusalAccessMismatch is the reason of the end entry of a restore that
// ErrRestoreAccessMismatch stopped.
const refusalAccessMismatch = "the backup was refused: it does not agree with the current access tables, " +
	"which this restore keeps; read the restore for the namespaces"

// endReasonOf returns the reason of the end entry of a restore that cause
// stopped: the text of the rule when a rule refused the backup or the start, the step that
// did not end, and empty for any other cause. The text holds active work, server constants
// and the name of a step only, so it holds nothing from the backup.
func endReasonOf(cause error) endReason {
	if active, ok := errors.AsType[*maintenance.ActiveWorkError](cause); ok && active != nil {
		return endReason{text: shortReason(active.Error()), denied: true}
	}

	if errors.Is(cause, localuser.ErrNoSignInPath) {
		return endReason{text: "the backup was refused: " + localuser.ErrNoSignInPath.Error(), denied: true}
	}

	// The names of the namespaces are in the restore row only.
	if errors.Is(cause, ErrRestoreAccessMismatch) {
		return endReason{text: refusalAccessMismatch, denied: true}
	}

	text, _ := stuckRestoreText(cause)

	return endReason{text: text, denied: false}
}

// shortReason cuts text to the longest reason that an audit entry holds. The
// row of the restore keeps the full text.
func shortReason(text string) string {
	const more = "..."

	runes := []rune(text)
	if len(runes) <= audit.MaxReasonLen {
		return text
	}

	return string(runes[:audit.MaxReasonLen-len(more)]) + more
}

// cleanAfterFailure deletes the temporary blob keys of the claim token of sc
// and drops the staging areas of a restore that fails, under the fence of the
// cleanup step, so that the staged data of a refused backup does not stay
// until the next restore. It runs after the failed end is stored: before it, a
// takeover could find the areas gone and the step recorded for a restore that
// still runs. It deletes only the keys of its own
// token: a holder that lost its claim must not delete the keys of the live
// holder. It does not return its error: the cleanup of the next restore drops
// what stays.
func (s *RestoreService) cleanAfterFailure(ctx context.Context, sc durable.StepContext, in restoreInput) {
	if err := s.deleteOwnTempKeys(ctx, in.ID, sc.Operation.Claim.Token); err != nil {
		s.logger.WarnContext(ctx, "temporary restore blobs of a failed restore were not deleted",
			slog.String("restore_id", in.ID.String()))
	}

	fence := sc.Operation.Claim.Step(RestoreStepCleanup)
	if _, err := s.live.CleanRestoreAreas(ctx, fence, in.ID, s.lockWait); err != nil &&
		!errors.Is(err, durable.ErrStepDone) {
		s.logger.WarnContext(ctx, "staging areas of a failed restore were not dropped",
			slog.String("restore_id", in.ID.String()))
	}
}

// deleteOwnTempKeys deletes the temporary blob keys of restore id under the
// claim token.
func (s *RestoreService) deleteOwnTempKeys(ctx context.Context, id RestoreID, token int64) error {
	if _, err := NewStagingArea(id, token); err != nil {
		return err
	}

	prefix := tempKeyPrefix + "/" + id.String() + "/" + strconv.FormatInt(token, 10) + "/"

	objects, err := listObjects(ctx, s.blobs, prefix)
	if err != nil {
		return fmt.Errorf("list the temporary blobs of restore %s: %w", id, err)
	}

	for _, obj := range objects {
		// Defense in depth: List filters by the prefix, but a store whose
		// List matches a plain string prefix returns other keys too. This
		// check stays so that the cleanup never deletes a live key.
		if !strings.HasPrefix(obj.Key.String(), prefix) {
			continue
		}

		if err := s.blobs.Delete(ctx, obj.Key); err != nil {
			return fmt.Errorf("delete a temporary blob of restore %s: %w", id, err)
		}
	}

	return nil
}

// request returns the request of in, for the log line of the restore.
func (in restoreInput) request() RestoreRequest {
	return RestoreRequest{
		BackupID: in.BackupID, PreBackupID: in.PreBackupID, CheckOnly: in.CheckOnly, Force: in.Force,
		RequestedBy: in.RequestedBy, KeepAccessTables: in.KeepAccessTables,
	}
}

// stepStage pins the manifest, checks the kinds, verifies the SQL part, and
// stages it into the area of this claim token, with the dev data strip on a
// production installation. Its result names the area for every later step.
func (s *RestoreService) stepStage(ctx context.Context, sc durable.StepContext, in restoreInput) ([]byte, error) {
	pinned, err := s.pinManifest(ctx, in.BackupID)
	if err != nil {
		return nil, err
	}

	// Layer 1: compare the kind of the backup with the kind of the live
	// installation before anything stages and before maintenance mode.
	dev, err := s.devKinds(ctx, pinned)
	if err != nil {
		return nil, err
	}

	area, stage, err := s.stageInput(ctx, in, sc.Fence, pinned, dev)
	if err != nil {
		return nil, err
	}

	if claimErr := s.checkStageClaim(ctx, sc.Fence, in.ID); claimErr != nil {
		return nil, claimErr
	}

	staged, report, err := s.live.StageRestore(ctx, area, stage)
	if err != nil {
		return nil, fmt.Errorf("stage backup %s for restore %s: %w", in.BackupID, in.ID, err)
	}

	// The names come after the stage: it refuses a backup of another schema
	// version with the two versions, and the names cannot be read from such a
	// backup.
	if nameErr := dev.readNames(ctx); nameErr != nil {
		return nil, nameErr
	}

	// The rows of the staged data name blobs too. The stage compares them with
	// the manifest, which was checked above; this check stays so that a row
	// key does not depend on that comparison. Nothing is applied yet: the
	// staging area is dropped by the cleanup of the failed restore.
	if keyErr := s.refuseKeys(ctx, sc.Fence, in, manifestBlobs(staged.Blobs)); keyErr != nil {
		return nil, keyErr
	}

	// The result of this step keeps the IDs, so the check comes before it.
	// Defense in depth: the check step checks them again and does not rely on
	// this one, because the result can come from another version of the server.
	if idErr := checkWrapperIDs(staged.WrapperIDs); idErr != nil {
		return nil, fmt.Errorf("stage backup %s: the staged records: %w", in.BackupID, idErr)
	}

	if dropErr := s.dropIssuerKeys(ctx, sc, in, area); dropErr != nil {
		return nil, dropErr
	}

	if recErr := s.recordLeftOut(ctx, sc, in, dev.leftOut); recErr != nil {
		return nil, recErr
	}

	if devErr := s.takeDevReport(ctx, dev, &stage, report); devErr != nil {
		return nil, devErr
	}

	dev.checkOnly = in.CheckOnly
	dev.report.Warnings = dev.warnings()
	dev.report.NotHeld = dev.notHeld
	dev.report.LeftOutJobs = dev.leftOut.Pointer()

	return encodeStageResult(in, area, pinned, staged.WrapperIDs, dev)
}

// takeDevReport keeps the report of a stage that looked for dev data in dev. It
// refuses dev data that this installation does not allow, and logs what the
// stage removed.
func (s *RestoreService) takeDevReport(
	ctx context.Context, dev *devRun, stage *RestoreStageInput, report DevStripReport,
) error {
	if stage.Strip {
		dev.report = report
	}

	if !dev.report.Empty() && !s.allowDev {
		return &devRefusalError{text: refusalSentence(reasonDevData, s.devHint)}
	}

	if stage.StripMode == DevStripRemove {
		s.logRemoval(ctx, dev.report)
	}

	return nil
}

// checkStageClaim checks the claim of f just before the stage of restore id
// copies the backup into its area. A holder that lost its claim before the
// stage copies nothing, and leaves no area that only a later restore drops. A
// restore whose row ended needs no stage, and no retry changes that, so the
// error is permanent.
//
// Defense in depth: the area carries the claim token, and the record of the
// step is fenced, so the swap never uses the area of a stale holder. This
// check stays so that a stale holder does not copy at all. It does not rely
// on the name of the area or on the record.
func (s *RestoreService) checkStageClaim(ctx context.Context, f durable.StepFence, id RestoreID) error {
	err := s.live.CheckRestoreFence(ctx, f, id)
	if err == nil {
		return nil
	}

	wrapped := fmt.Errorf("check the claim before the stage of restore %s: %w", id, err)
	if errors.Is(err, ErrRestoreNotRunning) {
		return durable.Permanent(wrapped)
	}

	return wrapped
}

// encodeStageResult encodes the result of the stage step of restore in.
// wrappers are the wrapper IDs that the staged records name. The result always
// has their list, also when it is empty.
func encodeStageResult(
	in restoreInput, area StagingArea, pinned pinnedManifest, wrappers []string, dev *devRun,
) ([]byte, error) {
	out, err := json.Marshal(stageResult{
		Area: area.String(), SQLSize: pinned.sqlSize, SQLSHA: hex.EncodeToString([]byte(pinned.sqlSHA)),
		Schema:  pinned.schema,
		Dialect: pinned.dialect, Kind: pinned.kind, Records: append([]string{}, wrappers...), Listed: nil,
		Digest: pinned.digest,
		Live:   dev.live, Report: dev.report,
	})
	if err != nil {
		return nil, fmt.Errorf("encode the stage result of restore %s: %w", in.ID, err)
	}

	return out, nil
}

// dropIssuerKeys removes the issuer keys of the staged namespaces that belong
// to another installation, and records each drop. The decision is for each
// namespace, by the primary installation that the staged data names. A check
// only run records nothing.
func (s *RestoreService) dropIssuerKeys(
	ctx context.Context, sc durable.StepContext, in restoreInput, area StagingArea,
) error {
	dropped, err := s.live.DropStagedIssuerKeys(ctx, area, s.installation)
	if err != nil {
		return fmt.Errorf("drop the issuer keys of other installations for restore %s: %w", in.ID, err)
	}

	if in.CheckOnly {
		return nil
	}

	for _, d := range dropped {
		if recErr := s.recordKeysDropped(ctx, sc, in, d); recErr != nil {
			return recErr
		}
	}

	return nil
}

// stageInput verifies the SQL part of the backup, and returns the staging
// area of the claim token and the input of the stage.
func (s *RestoreService) stageInput(
	ctx context.Context, in restoreInput, fence durable.StepFence, pinned pinnedManifest, dev *devRun,
) (StagingArea, RestoreStageInput, error) {
	var none RestoreStageInput

	manifest, err := s.readPinnedManifest(ctx, fence, in, pinned)
	if err != nil {
		return StagingArea{Restore: "", Token: 0}, none, err
	}

	// A key that a restore does not write refuses the restore before the
	// first byte is staged or written.
	if keyErr := s.refuseKeys(ctx, fence, in, manifest.Blobs); keyErr != nil {
		return StagingArea{Restore: "", Token: 0}, none, keyErr
	}

	if verifyErr := verifySQLPart(ctx, s.target, in.BackupID, manifest.Attempt, manifest.SQLFiles); verifyErr != nil {
		return StagingArea{Restore: "", Token: 0}, none, verifyErr
	}

	wantBlobs, err := restoreWantBlobs(manifest.Manifest, in.BackupID)
	if err != nil {
		return StagingArea{Restore: "", Token: 0}, none, err
	}

	// The stage applies the rules of a stored job to the staged rows, and refuses
	// a damaged one. This read applies them again, and names the jobs whose body
	// the backup left out.
	dev.readLeftOut = func(ctx context.Context) (LeftOutJobs, error) {
		p := attemptPrefix{id: in.BackupID, attempt: manifest.Attempt}

		left, readErr := s.backups.leftOutJobs(ctx, p, manifest.Manifest)
		if readErr != nil {
			return noLeftOutJobs(), fmt.Errorf("check the jobs of backup %s: %w", in.BackupID, readErr)
		}

		return left, nil
	}

	// A backup before an earlier restore holds no copy of the blobs that it
	// found missing or damaged. The restore leaves those keys as they are,
	// and its answer names them.
	if notHeld := findingsOf(manifest.Manifest); !notHeld.Empty() {
		dev.notHeld = &notHeld
		dev.nameNotHeld = func(ctx context.Context) (BlobFindings, error) {
			return namedFindings(ctx, s.target, manifest.Manifest)
		}
	}

	area, err := NewStagingArea(in.ID, fence.Token)
	if err != nil {
		return StagingArea{Restore: "", Token: 0}, none, err
	}

	// Layer 2: the staged data decides, not the kind in the manifest. The
	// strip runs in the area of this token only, before its record. A
	// check-only restore, and a production installation without the dev
	// setting, only detect.
	stage := RestoreStageInput{
		Open:  portableOpener(ctx, s.target, in.BackupID, manifest.Attempt),
		Want:  restoreWant(manifest.Manifest, wantBlobs),
		Files: manifest.SQLFiles, Options: StageOptions{
			BackupKind: pinned.kind, AllowDev: s.allowDev, RestoreAt: s.now().UTC(),
		},
		Strip: dev.production(), StripMode: DevStripDetect,
	}

	if dev.production() && s.allowDev && !in.CheckOnly {
		stage.StripMode = DevStripRemove
	}

	return area, stage, nil
}

// recordLeftOut records, as audit events of the restore, each ended job whose
// body the backup left out. A check only run records nothing.
func (s *RestoreService) recordLeftOut(
	ctx context.Context, sc durable.StepContext, in restoreInput, left LeftOutJobs,
) error {
	if in.CheckOnly {
		return nil
	}

	// The restore can still fail after this event, so the text says only what
	// the backup holds.
	head := "restore " + in.ID.String() + " reads backup " + in.BackupID.String() +
		", which holds ended jobs without their unreadable record: "

	for _, object := range left.Texts(head) {
		if err := s.live.RecordRestoreEvent(ctx, sc.Fence, in.ID, object); err != nil {
			return fmt.Errorf("record the left out jobs for restore %s: %w", in.ID, err)
		}
	}

	return nil
}

// recordKeysDropped records, as an audit event of the restore and in the log,
// that the restore did not restore the signing keys of the issuer of one
// namespace.
func (s *RestoreService) recordKeysDropped(
	ctx context.Context, sc durable.StepContext, in restoreInput, d IssuerKeysDropped,
) error {
	object := fmt.Sprintf("restore %s did not restore the signing keys of the OIDC issuer of namespace %s "+
		"(%d keys): backup %s holds the namespace of another installation, so the namespace gets new keys",
		in.ID, d.Namespace, d.Keys, in.BackupID)

	if err := s.live.RecordRestoreEvent(ctx, sc.Fence, in.ID, object); err != nil {
		return fmt.Errorf("record the drop of the issuer keys for restore %s: %w", in.ID, err)
	}

	s.logger.WarnContext(ctx, "the restore does not restore the signing keys of the OIDC issuer of a namespace",
		slog.String("restore_id", in.ID.String()), slog.String("backup_id", in.BackupID.String()),
		slog.String("namespace", d.Namespace), slog.Int64("keys", d.Keys))

	return nil
}

// stepCheck checks the key and the blobs of the backup against the pinned
// manifest, and stores the dev data report on the restore row. It only reads
// the staging area.
func (s *RestoreService) stepCheck(ctx context.Context, sc durable.StepContext, in restoreInput) ([]byte, error) {
	st, _, err := stageResultOf(sc.Operation)
	if err != nil {
		return nil, err
	}

	records, err := st.recordIDs()
	if err != nil {
		return nil, err
	}

	manifest, err := s.readPinnedManifest(ctx, sc.Fence, in, st.pinned())
	if err != nil {
		return nil, err
	}

	// The worker checks the minimum binary version of the live schema too:
	// the start ran on another instance, and a binary below the minimum must
	// not swap in data that it staged. The swap checks it again in its own
	// transaction. The error is a retry, so a newer worker can take it.
	// RestoreLive holds the check, so no live store skips it.
	if err = s.live.CheckBinaryMinimum(ctx); err != nil {
		return nil, fmt.Errorf("check the binary of restore %s: %w", in.ID, err)
	}

	if accessErr := s.checkKeptAccess(ctx, sc, in); accessErr != nil {
		return nil, accessErr
	}

	check := backupKeyCheck{target: s.target, peeker: s.live, id: in.BackupID, manifest: manifest.Manifest, key: s.key}

	// The worker of this step can run on another instance than the stage, so
	// the check of the staged records uses the key of this server.
	unproven, err := check.run(ctx, records)
	if err != nil {
		return nil, err
	}

	// Check the keys again: the check reads the target, which may have changed
	// since the stage. The refusal comes before any read of a blob.
	if keyErr := s.refuseKeys(ctx, sc.Fence, in, manifest.Blobs); keyErr != nil {
		return nil, keyErr
	}

	if err := verifyTargetBlobs(ctx, s.target, manifest.Blobs); err != nil {
		return nil, err
	}

	return nil, s.recordCheck(ctx, sc.Fence, in, st.Report, unproven)
}

// recordCheck stores the dev data report on the restore row. When the check
// could not prove the key-encryption key, the report names it, and a restore
// that goes on stores one audit event.
func (s *RestoreService) recordCheck(
	ctx context.Context, fence durable.StepFence, in restoreInput, report DevStripReport, unproven UnprovenKey,
) error {
	if unproven.ItemKeys > 0 && !in.CheckOnly {
		if err := s.live.RecordRestoreEvent(ctx, fence, in.ID, unprovenKeyAuditObject(in, unproven)); err != nil {
			return fmt.Errorf("record the unproven key of restore %s: %w", in.ID, err)
		}
	}

	if err := s.live.RecordRestoreReport(ctx, fence, in.ID, withUnproven(report, unproven)); err != nil {
		return fmt.Errorf("record the dev data report of restore %s: %w", in.ID, err)
	}

	return nil
}

// unprovenKeyAuditObject names the key-encryption key that restore in could not
// prove, for its audit entry.
func unprovenKeyAuditObject(in restoreInput, unproven UnprovenKey) string {
	return "restore " + in.ID.String() + " did not check the key-encryption key " + strconv.Quote(unproven.WrapperID) +
		": backup " + in.BackupID.String() + " holds no copy of the " + strconv.FormatInt(unproven.ItemKeys, 10) +
		" item keys that it wraps"
}

// withUnproven returns report with the key-encryption key that the check could
// not prove and its warning. It returns report when unproven has no count.
func withUnproven(report DevStripReport, unproven UnprovenKey) DevStripReport {
	if unproven.ItemKeys == 0 {
		return report
	}

	report.UnprovenKey = &unproven
	report.Warnings = append(slices.Clone(report.Warnings), WarnKeyNotProven)

	return report
}

// requireRecordIDs returns errNoRecordIDs when the stage result of op does not
// have the wrapper IDs of the staged records.
func requireRecordIDs(op durable.Operation) error {
	st, _, err := stageResultOf(op)
	if err != nil {
		return err
	}

	_, err = st.recordIDs()

	return err
}

// checkKeptAccess refuses a restore that keeps the access tables when a
// current access row names an entity that is not the same one in the backup.
// It runs before maintenance mode and before the backup of the live data, and
// also for a check-only restore, so the preview gives the refusal of the run.
//
// Defense in depth: the swap makes the same check under its own lock. This
// check stays so that the refusal comes before any change; the swap does not
// rely on it, because the live data can change between the two.
func (s *RestoreService) checkKeptAccess(ctx context.Context, sc durable.StepContext, in restoreInput) error {
	// A request that replaces the access tables never keeps them, so it needs
	// no read of the setting that decides about the others.
	if !in.KeepAccessTables || !s.decideSwap(ctx, in).KeepAccessTables {
		return nil
	}

	_, area, err := stageResultOf(sc.Operation)
	if err != nil {
		return err
	}

	if err := s.live.CheckKeptAccess(ctx, area); err != nil {
		return fmt.Errorf("check the kept access tables of restore %s: %w", in.ID, err)
	}

	return nil
}

// decideSwap makes the swap decision of in, with the decision of a test when
// one is set.
func (s *RestoreService) decideSwap(ctx context.Context, in restoreInput) SwapDecision {
	if s.decide != nil {
		return s.decide(ctx, in)
	}

	return s.swapDecision(ctx, in)
}

// stepEnter enters maintenance mode under the claim, and confirms it. A
// takeover after an enter of this restore that it did not confirm lists the
// active work again instead.
func (s *RestoreService) stepEnter(ctx context.Context, sc durable.StepContext, in restoreInput) ([]byte, error) {
	if in.CheckOnly {
		return nil, nil
	}

	// Defense in depth: the check step refuses a stage without the IDs of its
	// records too. This check stays because an earlier version of the server
	// can have run that step, and it reads only the stage result.
	if err := requireRecordIDs(sc.Operation); err != nil {
		return nil, err
	}

	opts := maintenance.EnterOptions{Force: in.Force, Writer: s.writer(sc.Fence, in.ID)}

	res, err := s.enterOrRecheck(ctx, in.ID, opts)

	canceled := canceledOf(res, err)
	s.logCanceled(ctx, in, sc.Fence, canceled)

	if err != nil {
		return nil, fmt.Errorf("enter maintenance mode for restore %s: %w", in.ID, err)
	}

	if recordErr := s.recordLeftJobs(ctx, in, sc.Fence, res.Left); recordErr != nil {
		return nil, recordErr
	}

	_, err = s.live.ConfirmRestoreMaintenance(ctx, sc.Fence, in.ID, maintenance.StateMaintenance, canceled)
	if err != nil {
		return nil, fmt.Errorf("confirm maintenance mode for restore %s: %w", in.ID, err)
	}

	return nil, nil
}

// enterOrRecheck enters maintenance mode, or, after a takeover that finds that
// this restore holds the mode, lists the active work again: work that raced
// the enter of the earlier holder can still run. A restore that entered and
// does not hold the mode lost it to an operator who left maintenance mode, so
// it enters again, or finds the mode of somebody else on.
func (s *RestoreService) enterOrRecheck(
	ctx context.Context, id RestoreID, opts maintenance.EnterOptions,
) (maintenance.EnterResult, error) {
	holds, err := s.live.HoldsRestoreMaintenance(ctx, id)
	if err != nil {
		return maintenance.EnterResult{
			Entered:  false,
			Canceled: nil,
			Left:     nil,
		}, fmt.Errorf(
			"read the maintenance flag of restore %s: %w",
			id,
			err,
		)
	}

	if !holds {
		return s.maintenance.EnterWith(ctx, opts)
	}

	return s.maintenance.RecheckWith(ctx, opts)
}

// canceledOf returns the units that an enter canceled, also when it failed.
func canceledOf(res maintenance.EnterResult, err error) []string {
	if active, ok := errors.AsType[*maintenance.ActiveWorkError](err); ok && active != nil {
		return active.Canceled
	}

	if canceled, ok := errors.AsType[*maintenance.CanceledError](err); ok && canceled != nil {
		return canceled.Canceled
	}

	return res.Canceled
}

// stepPreBackup takes the backup of the live data as its own durable
// operation, runs it on this step, waits for it, and moves the restore to
// applying with its ID. The start claims the backup for this instance, so a
// backup worker never runs it while this step does. A takeover finds the
// backup started and waits for it with Await. When no instance holds a
// claim, Await runs a pending backup operation: the next one that the
// runner claims, not one that it picks by ID. That is this backup, because
// only one backup runs at a time.
//
// The backup records each live blob that it found missing or damaged, and
// this step stores one audit event of the restore with the counts. Then it
// stops the restore before any change of the live data when the backup found
// a damaged live blob, or more missing live blobs than the bound allows. A
// restore never writes over a live blob.
func (s *RestoreService) stepPreBackup(ctx context.Context, sc durable.StepContext, in restoreInput) ([]byte, error) {
	if in.CheckOnly {
		return nil, nil
	}

	if err := s.startPreBackup(ctx, sc.Fence, in); err != nil {
		return nil, err
	}

	pre, err := s.backups.Await(ctx, in.PreBackupID)
	if err != nil {
		return nil, fmt.Errorf("backup live data before restore %s: %w", in.ID, preBackupFailure(err))
	}

	manifest, err := readManifest(ctx, s.target, pre.ID)
	if err != nil {
		return nil, fmt.Errorf("read the backup of the live data before restore %s: %w", in.ID, err)
	}

	found, err := namedFindings(ctx, s.target, manifest)
	if err != nil {
		return nil, fmt.Errorf("read the backup of the live data before restore %s: %w", in.ID, err)
	}

	if markErr := s.markRestoredCopies(ctx, sc, in, manifest, &found); markErr != nil {
		return nil, markErr
	}

	if recordErr := s.recordPreBackupFindings(ctx, sc.Fence, in, pre.ID, found); recordErr != nil {
		return nil, recordErr
	}

	if refused := checkLiveFindings(manifest, found, EffectiveMissingBlobLimit()); refused != nil {
		return nil, refused
	}

	out, err := json.Marshal(preBackupResult{Found: found})
	if err != nil {
		return nil, fmt.Errorf("encode the pre-backup result of restore %s: %w", in.ID, err)
	}

	if err := s.live.MarkRestoreApplying(ctx, sc.Fence, in.ID, pre.ID, out); err != nil {
		return nil, fmt.Errorf("mark restore %s applying: %w", in.ID, err)
	}

	return nil, nil
}

// startPreBackup starts the backup before restore in and runs it to its end
// on this step. A backup with that ID
// that exists already counts only when the input of its operation names this
// restore: an earlier try of this step, before a takeover. Any other backup,
// for example one that another restore or a person started, stops the
// restore with ErrPreBackupForeign and its audit event: the restore must not
// take the findings of a backup that did not read the live data for it.
func (s *RestoreService) startPreBackup(ctx context.Context, fence durable.StepFence, in restoreInput) error {
	err := s.backups.RunBeforeRestore(ctx, in.PreBackupID, in.ID)
	if err == nil {
		return nil
	}

	if !errors.Is(err, ErrAlreadyExists) {
		return fmt.Errorf("start the backup of the live data before restore %s: %w", in.ID, err)
	}

	owner, err := s.backups.StartedForRestore(ctx, in.PreBackupID)
	if err != nil {
		return fmt.Errorf("read the backup of the live data before restore %s: %w", in.ID, err)
	}

	if owner != in.ID {
		return s.failWithEvent(ctx, in, fence, preBackupForeignAuditObject(in),
			fmt.Errorf("backup %s: %w", in.PreBackupID, ErrPreBackupForeign))
	}

	return nil
}

// markRestoredCopies sets on found, the findings of the backup before restore
// in with manifest, which files the backup that in restores holds a copy of.
// A backup before the restore that found nothing reads nothing more.
func (s *RestoreService) markRestoredCopies(
	ctx context.Context, sc durable.StepContext, in restoreInput, manifest Manifest, found *BlobFindings,
) error {
	if found.Empty() {
		return nil
	}

	st, _, err := stageResultOf(sc.Operation)
	if err != nil {
		return err
	}

	restored, err := s.readPinnedManifest(ctx, sc.Fence, in, st.pinned())
	if err != nil {
		return err
	}

	markCopies(found, manifest, restored.Manifest)

	return nil
}

// preBackupResult is the result of the pre-backup step, stored in the step
// record under the fence of the step: what the backup before the restore
// found at the live blobs.
type preBackupResult struct {
	Found BlobFindings `json:"found"`
}

// preBackupFindingsOf returns what the backup before the restore of op found,
// from the stored result of the pre-backup step. It reports false for a step
// with no result, or with a result that does not decode.
func preBackupFindingsOf(op durable.Operation) (BlobFindings, bool) {
	none := BlobFindings{Named: 0, Missing: 0, Damaged: 0, DamagedHeld: 0, Keys: nil, Files: nil}

	rec, ok := op.Step(RestoreStepPreBackup)
	if !ok || len(rec.Result) == 0 {
		return none, false
	}

	var res preBackupResult
	if err := json.Unmarshal(rec.Result, &res); err != nil {
		return none, false
	}

	return res.Found, true
}

// checkPreBackupResult refuses the copy of blobs when the operation of sc
// holds no stored result of its pre-backup step, or when the result names
// damaged live blobs or more missing live blobs than the bound allows.
func (s *RestoreService) checkPreBackupResult(ctx context.Context, sc durable.StepContext, in restoreInput) error {
	found, ok := preBackupFindingsOf(sc.Operation)
	if !ok {
		return s.failWithEvent(ctx, in, sc.Fence, preBackupForeignAuditObject(in),
			fmt.Errorf("no result of the pre-backup step: %w", ErrPreBackupForeign))
	}

	if refused := checkFindings(found, EffectiveMissingBlobLimit(), found.Keys, found.Keys); refused != nil {
		return s.failWithEvent(ctx, in, sc.Fence, copyRefusedAuditObject(in, found), refused)
	}

	return nil
}

// recordPreBackupFindings stores one audit event of restore in when the
// backup pre before it found live blobs missing or damaged. The event is
// stored before the step is recorded and before the check of the bound, and
// a second store of one event changes nothing.
func (s *RestoreService) recordPreBackupFindings(
	ctx context.Context, fence durable.StepFence, in restoreInput, pre ID, found BlobFindings,
) error {
	if found.Empty() {
		return nil
	}

	if err := s.live.RecordRestoreEvent(ctx, fence, in.ID, preBackupFindingsAuditObject(in, pre, found)); err != nil {
		return fmt.Errorf("record the missing and damaged live blobs of restore %s: %w", in.ID, err)
	}

	s.logger.WarnContext(ctx, "backup before restore found live blobs that are missing or damaged",
		slog.String("restore_id", in.ID.String()), slog.String("backup_id", pre.String()),
		slog.Int("missing", found.Missing), slog.Int("damaged", found.Damaged), slog.Int("named", found.Named),
		slog.String("lost_state", lostStateTexts(found, maxStateTexts)))

	return nil
}

// stepCopyBlobs pins the manifest again and copies each blob that it names
// into the live store with checked bytes.
func (s *RestoreService) stepCopyBlobs(ctx context.Context, sc durable.StepContext, in restoreInput) ([]byte, error) {
	if in.CheckOnly {
		return nil, nil
	}

	st, _, err := stageResultOf(sc.Operation)
	if err != nil {
		return nil, err
	}

	// Defense in depth: the pre-backup step stops the restore at damaged
	// live blobs and at missing live blobs above the bound, and it refuses a
	// backup that this restore did not start. This check stays so that a
	// pre-backup step that was skipped, or a result that is gone, cannot let
	// the first write of a blob happen. It reads only the step record of
	// this operation, not the backup target or the backups table.
	if refused := s.checkPreBackupResult(ctx, sc, in); refused != nil {
		return nil, refused
	}

	manifest, err := s.readPinnedManifest(ctx, sc.Fence, in, st.pinned())
	if err != nil {
		return nil, err
	}

	// The bound stops a new backup. A manifest above it stays restorable: an
	// earlier version of the server wrote it, and the restore records the
	// count and the bound in the audit log before it copies the first blob.
	limit := s.unverifiedLimit()

	if count := len(manifest.Unverified); count > limit {
		if recErr := s.recordUnverifiedOverLimit(ctx, sc.Fence, in, count, limit); recErr != nil {
			return nil, recErr
		}
	}

	if recErr := s.recordNotHeld(ctx, sc.Fence, in, manifest.Manifest, st.Report.NotHeld); recErr != nil {
		return nil, recErr
	}

	// The registry files land first: each one is checked against its SHA-256
	// content key before it becomes visible, and the copy of the other blobs
	// then keeps the keys that hold the same bytes.
	if regErr := s.restoreRegistryFiles(ctx, sc, in, manifest); regErr != nil {
		return nil, regErr
	}

	return nil, s.copyManifestBlobs(ctx, sc.Fence, in, manifest)
}

// recordNotHeld stores one audit event of restore in when its backup names
// blobs that it holds no copy of, before the first copy: the restore leaves
// those keys as they are. named holds the findings of the stage step, which
// name the files. A second store of one event changes nothing.
func (s *RestoreService) recordNotHeld(
	ctx context.Context, fence durable.StepFence, in restoreInput, manifest Manifest, named *BlobFindings,
) error {
	found := findingsOf(manifest)
	if found.Empty() {
		return nil
	}

	if named != nil {
		found.Files = named.Files
	}

	if err := s.live.RecordRestoreEvent(ctx, fence, in.ID, notHeldAuditObject(in, found)); err != nil {
		return fmt.Errorf("record the blobs that backup %s does not hold for restore %s: %w", in.BackupID, in.ID, err)
	}

	return nil
}

// copyManifestBlobs copies each blob of the manifest into the live store.
//
// It checks the keys of the whole manifest before the first live key is
// written, so a refused key leaves no blob that an earlier entry wrote.
// Defense in depth: the stage, the check and the digest of the pinned manifest
// each stop a swapped manifest too. This check stays so that the copy does not
// depend on them.
func (s *RestoreService) copyManifestBlobs(
	ctx context.Context, fence durable.StepFence, in restoreInput, manifest checkedManifest,
) error {
	if keyErr := s.refuseKeys(ctx, fence, in, manifest.Blobs); keyErr != nil {
		return keyErr
	}

	if copyErr := s.copyBlobs(ctx, in, fence, manifest); copyErr != nil {
		return fmt.Errorf("copy blobs for restore %s: %w", in.ID, copyErr)
	}

	return nil
}

// copyBlobs copies each blob of manifest with copyBlob, at most
// restoreCopyConcurrency at a time. Each copy runs its own checks, and
// each write to the live store has its own fence check: no check covers
// more than one blob. The first error cancels the copies that run and stops
// the copies that wait.
//
// A key that the manifest names twice is copied once, so two copies never use one
// temporary key. The entries must agree: a key with two different sizes,
// checksums or seal flags fails the restore before any copy, as ErrCorrupt.
func (s *RestoreService) copyBlobs(
	ctx context.Context, in restoreInput, fence durable.StepFence, manifest checkedManifest,
) error {
	unique, err := s.uniqueBlobs(ctx, fence, in, manifest.Blobs)
	if err != nil {
		return err
	}

	return runBounded(ctx, unique, restoreCopyConcurrency, func(ctx context.Context, ref ManifestBlob) error {
		return s.copyBlob(ctx, in, fence, ref)
	})
}

// runBounded runs do for each item of items, at most limit at a time. The
// first error cancels the context of the runs that go on, stops the items that
// wait, and is the result. It returns only after every run ended.
func runBounded[T any](ctx context.Context, items []T, limit int, do func(context.Context, T) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg      sync.WaitGroup
		once    sync.Once
		first   error
		permits = make(chan struct{}, limit)
	)

	for _, item := range items {
		select {
		case permits <- struct{}{}:
		case <-ctx.Done():
		}

		if ctx.Err() != nil {
			break
		}

		wg.Go(func() {
			defer func() { <-permits }()

			if err := do(ctx, item); err != nil {
				once.Do(func() {
					first = err

					cancel()
				})
			}
		})
	}

	wg.Wait()

	if first != nil {
		return first
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("copy blobs: %w", err)
	}

	return nil
}

// stepSwap swaps the staging area of the stage result into the live data.
// The swap transaction checks the fence and records the step.
func (s *RestoreService) stepSwap(ctx context.Context, sc durable.StepContext, in restoreInput) ([]byte, error) {
	if in.CheckOnly {
		return nil, nil
	}

	_, area, err := stageResultOf(sc.Operation)
	if err != nil {
		return nil, err
	}

	// Defense in depth: the check step and the enter step refuse a stage
	// without the IDs of its records too. This check stays because an earlier
	// version of the server can have run both, and the swap is the last step
	// before the live data changes.
	if err := requireRecordIDs(sc.Operation); err != nil {
		return nil, err
	}

	if err := s.countSwapTry(ctx, sc, in); err != nil {
		return nil, err
	}

	// The decision is made once, here, and the store records it in the swap
	// transaction. Nothing is stored before that, so a retry of this step
	// decides again and the record cannot differ from the action. Only a
	// restore that would keep the access tables can widen, so the setting
	// never gives a caller a right that the route did not check
	// (server:restore).
	d := s.decideSwap(ctx, in)

	// Defense in depth: the store and the decoder of the swap record check the
	// decision too; this check stays so that a decision that keeps or widens
	// the access tables without the live row of each kept setting never leaves
	// the service. It does not rely on the store. The error is permanent: a
	// retry makes the same decision, so the restore fails and writes its
	// failure entry.
	if err := ValidateSwapDecision(d); err != nil {
		return nil, durable.Permanent(fmt.Errorf("swap decision of restore %s: %w", in.ID, err))
	}

	if _, err := s.live.ApplyRestoreArea(ctx, sc.Fence, area, d); err != nil {
		wrapped := fmt.Errorf("apply staged data for restore %s: %w", in.ID, err)

		// The store returns ErrCorrupt when it refuses a widened swap (the
		// live setting row does not say true). A retry decides the same way,
		// so this step makes the error permanent: the restore fails at once
		// and writes its failure entry.
		if errors.Is(err, ErrCorrupt) {
			return nil, durable.Permanent(wrapped)
		}

		// Maintenance mode ended after the backup of this restore began, so
		// no retry can make that backup hold the writes from that time.
		if errors.Is(err, maintenance.ErrStateChanged) {
			return nil, durable.Permanent(fmt.Errorf("%w: %w", ErrMaintenanceEnded, wrapped))
		}

		return nil, wrapped
	}

	return nil, nil
}

// countSwapTry counts the swap try of in on the restore row, under the fence
// of the step, with an audit entry at the first rollback and at the limit.
// Each earlier try rolled back: a swap that commits records its step. When
// MaxSwapRollbacks tries rolled back, it returns ErrSwapRollbackLimit, which
// ends the restore failed before the swap: the live data stays as it was. It
// returns the error of the count write as it is.
func (s *RestoreService) countSwapTry(ctx context.Context, sc durable.StepContext, in restoreInput) error {
	limit := strconv.Itoa(MaxSwapRollbacks)
	entries := []audit.Entry{
		s.restoreAuditEntry(in, "restore "+in.ID.String()+
			" swap rolled back and did not change the live data; the swap tries again, at most "+limit+" rollbacks"),
		s.restoreAuditEntry(in, "restore "+in.ID.String()+" swap rolled back "+limit+
			" times; the restore ends failed and the live data did not change"),
	}

	earlier, err := s.live.CountRestoreSwap(ctx, sc.Fence, in.ID, entries)
	if err != nil {
		return fmt.Errorf("count the swap try of restore %s: %w", in.ID, err)
	}

	if earlier > 0 {
		s.logger.WarnContext(ctx, "restore swap tries again after a rollback",
			slog.String("restore_id", in.ID.String()), slog.Int("rollbacks", earlier),
			slog.Int("limit", MaxSwapRollbacks))
	}

	// Defense in depth: the store stops the count at the limit, and this
	// check uses >= so that a count above the limit from another writer also
	// ends the tries. It does not rely on the store.
	if earlier >= MaxSwapRollbacks {
		return fmt.Errorf("swap of restore %s after %d rollbacks: %w", in.ID, earlier, ErrSwapRollbackLimit)
	}

	return nil
}

// stepAfterApply runs the after-apply hook, checks that each blob that the
// restored data names exists, and appends the audit entries of the restore
// in one fenced write, so they commit once.
func (s *RestoreService) stepAfterApply(ctx context.Context, sc durable.StepContext, in restoreInput) ([]byte, error) {
	if in.CheckOnly {
		return nil, nil
	}

	if err := s.waitForBlobDeletes(ctx, in); err != nil {
		return nil, err
	}

	if err := s.afterApplyChecks(ctx, sc, in); err != nil {
		return nil, err
	}

	entries, err := s.afterApplyEntries(ctx, sc.Operation, in, swappedFinished)
	if err != nil {
		return nil, err
	}

	err = s.live.PassRestoreChecks(ctx, sc.Fence, in.ID, entries)

	switch {
	case err == nil:
		return nil, nil
	case ctx.Err() != nil, errors.Is(err, durable.ErrClaimLost), errors.Is(err, durable.ErrCanceled),
		errors.Is(err, durable.ErrStepDone), errors.Is(err, namespace.ErrUnreachable):
		return nil, err
	case sc.Operation.Failures+1 < durable.DefaultMaxAttempts:
		return nil, fmt.Errorf("append the audit entries of restore %s: %w", in.ID, err)
	default:
		// The swap already happened, and the report is in the restore
		// record. The restore ends finished with a warning, and the error
		// goes to the log.
		s.logger.ErrorContext(ctx, "audit append failed", slog.String("restore_id", in.ID.String()))

		result := encodeAfterApply(afterApplyResult{AuditFailed: true})

		err = s.live.PassRestoreChecksUnaudited(ctx, sc.Fence, in.ID, result)
		if err != nil {
			return nil, fmt.Errorf("pass the checks of restore %s: %w", in.ID, err)
		}

		return nil, nil
	}
}

// waitForBlobDeletes reports ErrLiveBlobDeletes while a blob deleter holds a
// lease. A deleter takes its lease before each delete and releases it after,
// so the check of the named blobs waits for every delete that is in flight.
// A deleter that read the guard of the blob deletes before the restore
// started holds the restore back here until it releases its lease or the
// lease ends, and the check then finds a blob that the deleter removed and
// copies it again from the pinned backup. A failed read of the leases fails
// the step: it cannot tell whether a deleter is in flight, so the step checks
// nothing and finishes nothing.
func (s *RestoreService) waitForBlobDeletes(ctx context.Context, in restoreInput) error {
	live, err := s.leases.LiveLeases(ctx)
	if err != nil {
		return fmt.Errorf("read the live blob delete leases of restore %s: %w", in.ID, err)
	}

	if live > 0 {
		return fmt.Errorf("restore %s waits for %d live blob delete leases: %w", in.ID, live, ErrLiveBlobDeletes)
	}

	return nil
}

// afterApplyChecks runs the after-apply hook and checks that each blob that
// the restored data names exists. It copies a missing one only from the
// manifest that the stage pinned: a manifest that changed after the swap
// fails the restore, and this step writes nothing.
func (s *RestoreService) afterApplyChecks(ctx context.Context, sc durable.StepContext, in restoreInput) error {
	if s.afterApply != nil {
		if err := s.afterApply(ctx); err != nil {
			return fmt.Errorf("after the apply of restore %s: %w", in.ID, err)
		}
	}

	st, _, err := stageResultOf(sc.Operation)
	if err != nil {
		return err
	}

	manifest, err := s.readPinnedManifest(ctx, sc.Fence, in, st.pinned())
	if err != nil {
		return err
	}

	return s.checkNamedBlobs(ctx, in, sc.Fence, manifest)
}

// afterApplyEntries returns the audit entries of the restore of op: its own
// entry, the entries of its audit events (the work that its enter canceled
// and the live blobs that it refused to overwrite), which the swap removed with the old
// audit log, and the entries of the dev data report.
func (s *RestoreService) afterApplyEntries(
	ctx context.Context, op durable.Operation, in restoreInput, end swappedEnd,
) ([]audit.Entry, error) {
	st, _, err := stageResultOf(op)
	if err != nil {
		return nil, err
	}

	events, err := s.live.RestoreEvents(ctx, in.ID)
	if err != nil {
		return nil, fmt.Errorf("read the audit events of restore %s: %w", in.ID, err)
	}

	own := s.restoreAuditEntry(in, s.restoreAuditObject(in, end, accessModeText(op)))
	if end == swappedFailed {
		own.Outcome = audit.OutcomeFailure
	}

	entries := []audit.Entry{own}

	if settingEntry, ok := s.settingAuditEntry(op, in); ok {
		entries = append(entries, settingEntry)
	}

	for _, object := range events {
		entries = append(entries, s.restoreAuditEntry(in, object))
	}

	kept, err := swapCountsOf(op)
	if err != nil {
		return nil, err
	}

	if kept.ExpiredUpdateLeases > 0 {
		entries = append(entries, s.restoreAuditEntry(in, expiredUpdateLeasesAuditObject(in, kept.ExpiredUpdateLeases)))
	}

	for _, object := range heldUnitAuditObjects(in, kept.HeldUnits) {
		entries = append(entries, s.restoreAuditEntry(in, object))
	}

	if kept.Jobs.Ended() > 0 {
		entries = append(entries, s.restoreAuditEntry(in, endedJobsAuditObject(in, kept.Jobs)))
	}

	if !kept.Notifications.Empty() {
		entries = append(entries, s.restoreAuditEntry(in, endedNotificationsAuditObject(in, kept.Notifications)))
	}

	for _, object := range devAuditObjects(in.ID, in.BackupID, st.Report) {
		entries = append(entries, s.restoreAuditEntry(in, object))
	}

	return entries, nil
}

// swapCountsOf returns the counts of the swap step of op: the update leases
// that it expired, the jobs that it ended, and what it did with the runners and
// the join tokens. It returns zeros when the step has no result.
func swapCountsOf(op durable.Operation) (KeepAccessResult, error) {
	rec, ok := op.Step(RestoreStepSwap)
	if !ok || len(rec.Result) == 0 {
		var none KeepAccessResult

		return none, nil
	}

	kept, err := DecodeRestoreSwap(rec.Result)
	if err != nil {
		return KeepAccessResult{}, durable.Permanent(err)
	}

	return kept, nil
}

// heldUnitAuditObjects names each unit that has an open change hold after the
// restore in, for one audit entry each. No change of such a unit starts until a
// person releases the hold.
func heldUnitAuditObjects(in restoreInput, units []string) []string {
	objects := make([]string, 0, len(units))

	for i, id := range units {
		if i == MaxHeldUnits {
			return append(objects, "restore "+in.ID.String()+" keeps a change hold on more than "+
				strconv.Itoa(MaxHeldUnits)+" units: this entry stands for the other units")
		}

		objects = append(objects, "restore "+in.ID.String()+" keeps a change hold on the unit "+id+
			": examine the infrastructure, then release the hold")
	}

	return objects
}

// endedJobsAuditObject returns the audit object of the count of the jobs that
// the swap of the restore in ended, and of the workspaces that stay locked.
func endedJobsAuditObject(in restoreInput, jobs JobChanges) string {
	noun := " jobs"
	if jobs.Ended() == 1 {
		noun = " job"
	}

	text := "restore " + in.ID.String() + " ended " + strconv.FormatInt(jobs.Ended(), 10) + noun +
		" of backup " + in.BackupID.String() + ", " + strconv.FormatInt(jobs.Failed, 10) +
		" of them as failed: a person starts a new job to make a new plan"

	if jobs.LockedWorkspaces > 0 {
		text += "; workspaces locked by a restore: " + strconv.FormatInt(jobs.LockedWorkspaces, 10)
	}

	return text
}

// expiredUpdateLeasesAuditObject names the update leases that restore in
// expired, for its audit entry: the backup holds the leases of updates that ran
// when it was made, and no CLI can use them after the restore.
func expiredUpdateLeasesAuditObject(in restoreInput, expired int64) string {
	noun := " running updates"
	if expired == 1 {
		noun = " running update"
	}

	return "restore " + in.ID.String() + " expired the lease of " + strconv.FormatInt(expired, 10) +
		noun + " of backup " + in.BackupID.String() +
		": the updates stay running and keep their stacks locked until an operator cancels them"
}

// afterApplyResult is the result of the after-apply step.
type afterApplyResult struct {
	// AuditFailed is true when the audit entries of the restore were not
	// written on the last attempt of the step.
	AuditFailed bool `json:"auditFailed"`
}

// RestoreAuditResult is the step result that AppendRestoreAudit records.
// Older servers wrote no result and recorded the same step on a failure.
// The first entry names the outcome of the restore.
func RestoreAuditResult(entries []audit.Entry) []byte {
	if len(entries) == 0 || entries[0].Outcome != audit.OutcomeSuccess {
		return nil
	}

	return encodeAfterApply(afterApplyResult{AuditFailed: false})
}

// encodeAfterApply encodes r as the result of the after-apply step.
func encodeAfterApply(r afterApplyResult) []byte {
	if r.AuditFailed {
		return []byte(`{"auditFailed":true}`)
	}

	return []byte(`{"auditFailed":false}`)
}

// auditFailedOf reports whether the after-apply step of op recorded that the
// audit entries were not written. A result that does not decode reports a
// failure: the warning then shows instead of a silent gap.
func auditFailedOf(op durable.Operation) bool {
	rec, ok := op.Step(RestoreStepAfterApply)
	if !ok || len(rec.Result) == 0 {
		return false
	}

	var r afterApplyResult
	if err := json.Unmarshal(rec.Result, &r); err != nil {
		return true
	}

	return r.AuditFailed
}

// stepLeave leaves the maintenance mode that this restore holds, and confirms
// the state. The hold of the server keeps maintenance mode.
func (s *RestoreService) stepLeave(ctx context.Context, sc durable.StepContext, in restoreInput) ([]byte, error) {
	if in.CheckOnly {
		return nil, nil
	}

	rec, ok := sc.Operation.Step(RestoreStepEnterMaintenance)
	if !ok {
		return nil, durable.Permanent(fmt.Errorf("restore %s has no enter result: %w", in.ID, ErrCorrupt))
	}

	enter, err := DecodeRestoreMaintenance(rec.Result)
	if err != nil {
		return nil, durable.Permanent(err)
	}

	want, err := s.leave(ctx, sc.Fence, in.ID, enter)
	if err != nil {
		return nil, err
	}

	if _, err := s.live.ConfirmRestoreMaintenance(ctx, sc.Fence, in.ID, want, nil); err != nil {
		return nil, fmt.Errorf("confirm the leave of maintenance mode for restore %s: %w", in.ID, err)
	}

	return nil, nil
}

// stateAfterLeave returns the installation state after the leave of restore id.
// The store keeps the mode when another caller entered it too, so the leave
// step confirms the state that is on.
func (s *RestoreService) stateAfterLeave(ctx context.Context, id RestoreID) (maintenance.State, error) {
	state, err := s.maintenance.Get(ctx)
	if err != nil {
		return "", fmt.Errorf("read the installation state for restore %s: %w", id, err)
	}

	if state == maintenance.StateMaintenance {
		s.logger.InfoContext(ctx, "The restore does not end maintenance mode, because another caller entered it too. "+
			"An administrator must leave maintenance mode", slog.String("restore_id", id.String()))
	}

	return state, nil
}

// leave leaves maintenance mode when this restore entered it and still holds
// it, and returns the state that the leave step confirms.
func (s *RestoreService) leave(
	ctx context.Context, fence durable.StepFence, id RestoreID, enter RestoreMaintenanceResult,
) (maintenance.State, error) {
	holds, err := s.live.HoldsRestoreMaintenance(ctx, id)
	if err != nil {
		return "", fmt.Errorf("read the maintenance flag of restore %s: %w", id, err)
	}

	// Defense in depth: the store refuses a leave of a restore that does not
	// hold the mode in its transaction too; this check stays so that the step
	// ends with the state that is on. It does not rely on the store.
	if !enter.Entered || !holds {
		// The maintenance mode of an operator stays.
		state, getErr := s.maintenance.Get(ctx)
		if getErr != nil {
			return "", fmt.Errorf("read the installation state for restore %s: %w", id, getErr)
		}

		return state, nil
	}

	err = s.maintenance.LeaveWith(ctx, s.writer(fence, id))

	switch {
	case err == nil:
		return s.stateAfterLeave(ctx, id)
	case errors.Is(err, maintenance.ErrHeld):
		return maintenance.StateMaintenance, nil
	default:
		return "", fmt.Errorf("leave maintenance mode after restore %s: %w", id, err)
	}
}

// stepCleanup deletes the temporary blob keys of this restore and of each
// restore that ended, then drops the old live data and the staging areas.
func (s *RestoreService) stepCleanup(ctx context.Context, sc durable.StepContext, in restoreInput) ([]byte, error) {
	// The deletes change a store that the fence does not guard, so the claim is
	// checked just before them. A holder that lost its claim deletes nothing.
	// The check reads the fence before the row, so ErrRestoreNotRunning comes
	// from a live holder: the cleanup of a row that ended goes on.
	//
	// Defense in depth: the drop of the areas below checks the fence in its own
	// transaction. This check stays because that transaction does not cover the
	// blob store.
	if err := s.live.CheckRestoreFence(ctx, sc.Fence, in.ID); err != nil && !errors.Is(err, ErrRestoreNotRunning) {
		return nil, fmt.Errorf("check the claim before the cleanup of restore %s: %w", in.ID, err)
	}

	if err := s.deleteTempKeys(ctx, in.ID); err != nil {
		return nil, err
	}

	_, err := s.live.CleanRestoreAreas(ctx, sc.Fence, in.ID, s.lockWait)

	switch {
	case err == nil:
		return nil, nil
	case errors.Is(err, ErrRestoreBusy):
		return nil, s.deferCleanup(ctx, sc, in, err)
	default:
		return nil, fmt.Errorf("clean the areas of restore %s: %w", in.ID, err)
	}
}

// cleanupWaitText is the reason that the restore row stores for a cleanup
// that waits for a lock on the old data.
const cleanupWaitText = "a database session holds a lock on the old data; the cleanup tries again"

// deferCleanup counts the wait busy of the cleanup of in on the restore row,
// with an audit entry at the first wait and at the limit, under the fence of
// the step. Below MaxCleanupDeferrals it returns busy, so the runner releases
// the claim and tries the step again with no failure. At the limit it
// returns ErrCleanupDeferralLimit, which ends the restore failed after its
// swap: the restored data stays live. It returns the error of the count
// write as it is.
func (s *RestoreService) deferCleanup(
	ctx context.Context, sc durable.StepContext, in restoreInput, busy error,
) error {
	entries := []audit.Entry{
		s.restoreAuditEntry(in, "restore "+in.ID.String()+
			" cleanup waits for a lock on the old data; the cleanup tries again, at most "+
			strconv.Itoa(MaxCleanupDeferrals)+" times"),
		s.restoreAuditEntry(in, "restore "+in.ID.String()+" cleanup stopped after "+
			strconv.Itoa(MaxCleanupDeferrals)+
			" waits for a lock on the old data; the restored data is live and the old data stays"),
	}

	count, err := s.live.DeferRestoreCleanup(ctx, sc.Fence, in.ID, cleanupWaitText, entries)
	if err != nil {
		return fmt.Errorf("count the cleanup wait of restore %s: %w", in.ID, err)
	}

	s.logger.WarnContext(ctx, "restore cleanup waits for a lock on the old data",
		slog.String("restore_id", in.ID.String()), slog.Int("waits", count),
		slog.Int("limit", MaxCleanupDeferrals))

	// Defense in depth: the store stops the count at the limit, and this
	// check uses >= so that a count above the limit from another writer
	// also ends the waits. It does not rely on the store.
	if count >= MaxCleanupDeferrals {
		return fmt.Errorf("clean the areas of restore %s after %d waits: %w", in.ID, count, ErrCleanupDeferralLimit)
	}

	return fmt.Errorf("clean the areas of restore %s, wait %d of %d: %w", in.ID, count, MaxCleanupDeferrals, busy)
}

// stepFinish ends the restore row succeeded with the final dev report.
func (s *RestoreService) stepFinish(ctx context.Context, sc durable.StepContext, in restoreInput) ([]byte, error) {
	st, _, err := stageResultOf(sc.Operation)
	if err != nil {
		return nil, err
	}

	// The check step stored the key that it could not prove on the restore row:
	// the write of the report records that step, so it has no result of its own.
	row, err := s.live.GetRestore(ctx, in.ID)
	if err != nil {
		return nil, fmt.Errorf("read restore %s before its end: %w", in.ID, err)
	}

	report := st.Report
	if row.DevReport != nil && row.DevReport.UnprovenKey != nil {
		report = withUnproven(report, *row.DevReport.UnprovenKey)
	}

	report, err = withSwapChanges(report, sc.Operation)
	if err != nil {
		return nil, err
	}

	if auditFailedOf(sc.Operation) {
		report.Warnings = append(slices.Clone(report.Warnings), WarnAuditAppendFailed)
	}

	report = withPreBackupFindings(report, sc.Operation)

	end := RestoreEnd{
		ID: in.ID, State: RestoreSucceeded, Error: "", EndedAt: s.now().UTC(), DevReport: &report,
		LeaveMaintenance: false, Audit: nil,
		LiveUnchanged: false,
	}

	if _, err := s.live.FinishRestore(ctx, sc.Fence, end); err != nil {
		return nil, fmt.Errorf("finish restore %s: %w", in.ID, err)
	}

	s.logRestore(ctx, restoreOutcome{
		id: in.ID, req: in.request(), state: RestoreSucceeded, errText: "", full: nil,
		access: accessModeText(sc.Operation),
	})

	return nil, nil
}

// withPreBackupFindings returns report with what the backup before the
// restore of op found at the live blobs, and the warning of missing live
// blobs when it found any. A restore that went on found no damaged blob.
func withPreBackupFindings(report DevStripReport, op durable.Operation) DevStripReport {
	found, ok := preBackupFindingsOf(op)
	if !ok || found.Empty() {
		return report
	}

	report.PreBackupFound = &found

	if found.Missing > 0 {
		report.Warnings = append(slices.Clone(report.Warnings), WarnMissingLiveBlobs)
	}

	return report
}

// withSwapChanges returns report with what the swap of op purged and redacted
// again, what it did with the signing keys of the OIDC issuer, what it changed
// in the jobs, runners, join tokens, held units and notifications of the
// backup, what it did with the retracted profile revisions, and the warnings of
// the changes that need a person.
func withSwapChanges(report DevStripReport, op durable.Operation) (DevStripReport, error) {
	kept, err := swapCountsOf(op)
	if err != nil {
		return DevStripReport{}, err
	}

	// The extra ID signals overflow. It is not part of the report.
	report.HeldUnits = slices.Clone(kept.HeldUnits[:min(len(kept.HeldUnits), MaxHeldUnits)])
	report.MoreHeldUnits = len(kept.HeldUnits) > MaxHeldUnits

	if !kept.Jobs.Empty() {
		report.Jobs = &kept.Jobs
	}

	if !kept.Shreds.Empty() {
		report.Shreds = &kept.Shreds
	}

	if !kept.IssuerKeys.Empty() {
		report.IssuerKeys = &kept.IssuerKeys
		report.Warnings = append(slices.Clone(report.Warnings), kept.IssuerKeys.warnings()...)
	}

	if !kept.Notifications.Empty() {
		report.Notifications = &kept.Notifications
	}

	if !kept.Retractions.Empty() {
		report.Retractions = &kept.Retractions
	}

	if kept.Runners.Empty() {
		return report, nil
	}

	report.Runners = &kept.Runners

	if kept.Runners.ActiveRunners > 0 || kept.Runners.OpenJoinTokens > 0 {
		report.Warnings = append(slices.Clone(report.Warnings), WarnRunnersActive)
	}

	return report, nil
}

// restoreWriter is the maintenance.StateWriter of one restore step: each
// state write checks the fence of the step in its transaction.
type restoreWriter struct {
	s     *RestoreService
	fence durable.StepFence
	id    RestoreID
}

// writer returns the state writer of the step of fence.
func (s *RestoreService) writer(fence durable.StepFence, id RestoreID) restoreWriter {
	return restoreWriter{s: s, fence: fence, id: id}
}

// SetStateIf implements maintenance.StateWriter.
func (w restoreWriter) SetStateIf(ctx context.Context, expected, next maintenance.State) error {
	if err := w.s.live.SetRestoreMaintenance(ctx, w.fence, w.id, expected, next); err != nil {
		return fmt.Errorf("set the installation state for restore %s: %w", w.id, err)
	}

	return nil
}

// LeaveMaintenance implements maintenance.StateWriter.
func (w restoreWriter) LeaveMaintenance(ctx context.Context) error {
	if err := w.s.live.LeaveRestoreMaintenance(ctx, w.fence, w.id); err != nil {
		return fmt.Errorf("leave maintenance mode for restore %s: %w", w.id, err)
	}

	return nil
}

// Check implements maintenance.StateWriter: it reads the operation again and
// reports durable.ErrClaimLost unless the claim of the fence still holds it.
// Then it stores the cancel of unit as an audit event of the restore, under
// the fence, so the record exists before the cancel and survives the swap and
// a takeover, and writes the log line of the attempt. Every attempt gets this
// line, also one that cancels nothing.
func (w restoreWriter) Check(ctx context.Context, unit string) error {
	op, err := w.s.operations.Get(ctx, w.fence.Operation)
	if err != nil {
		return fmt.Errorf("read the operation of restore %s: %w", w.id, err)
	}

	// Defense in depth: the fenced write below checks the claim in its
	// transaction too; this read stays so that a lost claim stops before any
	// write.
	if _, done := op.Step(w.fence.Step); op.State != durable.StateRunning || op.Claim.Token != w.fence.Token ||
		op.CancelRequested || done {
		return fmt.Errorf("restore %s: %w", w.id, durable.ErrClaimLost)
	}

	object := canceledAuditObject(w.id, w.fence.Token, unit)
	if err := w.s.live.RecordRestoreEvent(ctx, w.fence, w.id, object); err != nil {
		return fmt.Errorf("record the cancel of %s for restore %s: %w", unit, w.id, err)
	}

	w.s.logger.WarnContext(ctx, "restore attempted to cancel the active work", slog.String("restore_id", w.id.String()),
		slog.Int64("token", w.fence.Token), slog.String("unit", unit))

	return nil
}

// Actor implements maintenance.StateWriter.
func (w restoreWriter) Actor() string {
	return "restore " + w.id.String() + " claim token " + strconv.FormatInt(w.fence.Token, 10)
}

// maxLeftJobs bounds the jobs that the audit log names for one enter. The
// last event of a longer list holds the count of the others.
const maxLeftJobs = 100

// recordLeftJobs stores an audit event of the restore for each job that still
// changes resources after a forced enter, or when maintenance mode was on
// already, and writes one log line for each. The events survive the
// swap, which replaces the audit log and the jobs. A second call with the same
// jobs changes nothing.
func (s *RestoreService) recordLeftJobs(
	ctx context.Context, in restoreInput, fence durable.StepFence, left []string,
) error {
	names := left
	if len(left) > maxLeftJobs {
		names = append(slices.Clone(left[:maxLeftJobs]), strconv.Itoa(len(left)-maxLeftJobs)+" more jobs")
	}

	for _, name := range names {
		s.logger.WarnContext(ctx, "restore goes on while a job changes resources",
			slog.String("restore_id", in.ID.String()), slog.Int64("token", fence.Token), slog.String("job", name))

		object := "restore " + in.ID.String() + " went on; the result and the state can be lost of: " + name
		if err := s.live.RecordRestoreEvent(ctx, fence, in.ID, object); err != nil {
			return fmt.Errorf("record a job that restore %s left: %w", in.ID, err)
		}
	}

	return nil
}

// logCanceled writes one log line for each unit of work that an enter of the
// restore canceled and confirmed, with the restore ID, the claim token and
// the unit name. The writer writes the line of every attempt, before the
// cancel, so this line names only the confirmed cancels. The audit entry of
// each cancel comes from the audit event that the writer stored before the
// cancel.
func (s *RestoreService) logCanceled(ctx context.Context, in restoreInput, fence durable.StepFence, units []string) {
	if len(units) == 0 {
		return
	}

	for _, unit := range units {
		s.logger.WarnContext(ctx, "restore canceled the active work", slog.String("restore_id", in.ID.String()),
			slog.Int64("token", fence.Token), slog.String("unit", unit))
	}
}

// differingBlobAuditObject names the refusal to overwrite the live key by
// restore in, for its audit entry: the live key holds other bytes than the
// backup, and the restore stops with ErrCorrupt and writes nothing over them.
func differingBlobAuditObject(in restoreInput, key string) string {
	return "restore " + in.ID.String() + " refused to overwrite live blob " + strconv.Quote(truncateKey(key)) +
		" whose bytes differ from backup " + in.BackupID.String()
}

// preBackupFindingsAuditObject names what the backup pre before restore in
// found at the live blobs, for its audit entry: the counts and the first
// keys. The keys come from checked entries of the manifest, quoted.
func preBackupFindingsAuditObject(in restoreInput, pre ID, found BlobFindings) string {
	return firstFindings("backup "+pre.String()+" before restore "+in.ID.String()+" found "+
		strconv.Itoa(found.Missing)+" missing and "+strconv.Itoa(found.Damaged)+" damaged live blobs of "+
		strconv.Itoa(found.Named)+", first ", found)
}

// notHeldAuditObject names the blobs that the backup of restore in holds no
// copy of, for its audit entry: the counts, the first keys and the first files.
func notHeldAuditObject(in restoreInput, found BlobFindings) string {
	return firstFindings("restore "+in.ID.String()+" leaves out "+strconv.Itoa(found.Missing+found.Damaged)+
		" blobs that backup "+in.BackupID.String()+" names and does not hold, first ", found)
}

// maxFileTextBytes bounds the text of one file in an audit text, so that the
// text also has space for other keys.
const maxFileTextBytes = maxRestoreEventBytes / 2

// firstFindings adds the first files of found to head, an audit text: each key,
// quoted, with the text of its file. It stops before the text is longer than
// an audit event allows, and then gives the count of the files that it left
// out: long names or many files never stop a restore at its own audit entry.
func firstFindings(head string, found BlobFindings) string {
	total := found.Missing + found.Damaged
	parts := make([]string, 0, MaxReportedBlobKeys)

	for i := range min(len(found.Files), MaxReportedBlobKeys) {
		file := &found.Files[i]
		part := strconv.Quote(truncateKey(file.Key))
		// A text of many long names gives way to the other keys.
		if text := file.shortText(maxFileTextBytes); text != "" {
			part += " (" + text + ")"
		}

		parts = append(parts, part)
	}

	if len(parts) == 0 {
		for _, key := range found.Keys[:min(len(found.Keys), MaxReportedBlobKeys)] {
			parts = append(parts, strconv.Quote(truncateKey(key)))
		}
	}

	out := head
	shown := 0

	for _, part := range parts {
		next := out + part
		if shown > 0 {
			next = out + ", " + part
		}

		if len(next)+len(andMore(total)) > maxRestoreEventBytes {
			break
		}

		out = next
		shown++
	}

	if rest := total - shown; rest > 0 {
		out += andMore(rest)
	}

	return out
}

// andMore returns the end of a list that leaves out n files.
func andMore(n int) string {
	return ", and " + strconv.Itoa(n) + " more"
}

// copyRefusedAuditObject names the stop of restore in at the copy step, for
// its audit entry: the stored result of the backup before it names damaged
// live blobs, or more missing live blobs than the bound allows.
func copyRefusedAuditObject(in restoreInput, found BlobFindings) string {
	return "restore " + in.ID.String() + " refused to copy blobs: the backup before it found " +
		strconv.Itoa(found.Missing) + " missing and " + strconv.Itoa(found.Damaged) + " damaged live blobs of " +
		strconv.Itoa(found.Named)
}

// preBackupForeignAuditObject names the stop of restore in at a backup before
// it that it did not start, for its audit entry.
func preBackupForeignAuditObject(in restoreInput) string {
	return "restore " + in.ID.String() + " refused backup " + in.PreBackupID.String() +
		" as the backup before it: this restore did not start it"
}

// changedManifestAuditObject names the refusal of a manifest that is not the
// one that the stage of restore in checked, for its audit entry.
func changedManifestAuditObject(in restoreInput) string {
	return "restore " + in.ID.String() + " refused backup " + in.BackupID.String() +
		": its manifest changed during the restore"
}

// changedObjectAuditObject names the stop of restore in at a blob that the
// backup target does not hold with the bytes of the manifest, for its audit
// entry. The restore wrote nothing to the live key.
func changedObjectAuditObject(in restoreInput, key string) string {
	return "restore " + in.ID.String() + " stopped at blob " + strconv.Quote(truncateKey(key)) + ": backup " +
		in.BackupID.String() + " has no object with the bytes that its manifest names, " +
		"nothing was written to the live key"
}

// stagedDiffersAuditObject names the stop of restore in at a blob whose staged
// copy differs from the backup, for its audit entry. The restore wrote
// nothing to the live key.
func stagedDiffersAuditObject(in restoreInput, key string) string {
	return "restore " + in.ID.String() + " stopped at blob " + strconv.Quote(truncateKey(key)) +
		": the staged copy differs from backup " + in.BackupID.String() + ", nothing was written to the live key"
}

// writtenDiffersAuditObject names the stop of restore in at a blob whose bytes
// failed the check after the write to the live key, for its audit entry. The
// live key holds the bytes that failed the check.
func writtenDiffersAuditObject(in restoreInput, key string) string {
	return "restore " + in.ID.String() + " wrote blob " + strconv.Quote(truncateKey(key)) +
		" and its bytes failed the check after the write, backup " + in.BackupID.String()
}

// canceledAuditObject names the attempt to cancel one unit of active work by
// the enter of restore id with the claim token, for its audit entry. The
// writer stores the entry before the cancel runs, so the text names an
// attempt, not a result.
func canceledAuditObject(id RestoreID, token int64, unit string) string {
	return "restore " + id.String() + " claim token " + strconv.FormatInt(token, 10) +
		" attempted to cancel the active work: " + unit
}

// endBeforeSwapAuditObject names the end of restore in before its swap, for
// its audit entry. The swap did not run, so the live state, the history and
// the access tables did not change. The text names no table as replaced.
func endBeforeSwapAuditObject(in restoreInput, end string) string {
	return "restore " + in.ID.String() + " of backup " + in.BackupID.String() + " " + end +
		" before the swap. The live state, history and access tables did not change."
}

// restoreAuditObject names one restore that swapped for its audit entry, with
// what the swap did to the access tables (mode, from the recorded decision), and, when end is swappedFailed,
// that the restore failed after the swap.
func (s *RestoreService) restoreAuditObject(in restoreInput, end swappedEnd, mode string) string {
	verb := ""
	if end == swappedFailed {
		verb = " failed after the swap"
	}

	return "restore " + in.ID.String() + " of backup " + in.BackupID.String() + verb + " (access tables " + mode +
		s.devFlagText() + ")"
}

// restoreAuditEntry returns an audit entry of the restore in with object.
func (s *RestoreService) restoreAuditEntry(in restoreInput, object string) audit.Entry {
	return audit.Entry{
		At:            s.now().UTC(),
		Namespace:     audit.ServerScope,
		Subject:       in.RequestedBy,
		IDPSubject:    "",
		TokenID:       "",
		Action:        string(identity.ActionServerRestore),
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// tempKey returns the temporary key of blob key for the restore id and the
// claim token.
func tempKey(id RestoreID, token int64, key string) (blob.Key, error) {
	// Defense in depth: the input check and NewStagingArea check id and
	// token; these checks stay so that no other value reaches a key.
	if _, err := NewStagingArea(id, token); err != nil {
		return "", err
	}

	tmp, err := blob.ParseKey(tempKeyPrefix + "/" + id.String() + "/" + strconv.FormatInt(token, 10) + "/" + key)
	if err != nil {
		return "", fmt.Errorf("temporary key of blob %q: %w", key, err)
	}

	return tmp, nil
}

// copyBlob refuses a key that a restore does not write, then copies the blob
// of ref into the live store with copyCheckedKey.
//
// Defense in depth: the steps check the whole manifest before they copy. This
// check stays so that no caller of copyBlob, such as the repair of
// after-apply, can write a key that a restore does not write.
func (s *RestoreService) copyBlob(
	ctx context.Context,
	in restoreInput,
	fence durable.StepFence,
	ref ManifestBlob,
) error {
	if keyErr := s.refuseKeys(ctx, fence, in, []ManifestBlob{ref}); keyErr != nil {
		return keyErr
	}

	return s.copyCheckedKey(ctx, in, fence, ref)
}

// copyCheckedKey copies one blob of the backup into the live store with
// checked bytes. Blobs are write-once: it never replaces a live key that it
// saw, and it never deletes one:
//
//  1. A live key that holds the bytes of the manifest stays.
//  2. A live key with other bytes stops the restore with ErrCorrupt. The audit
//     event of the refusal is stored under the fence, and nothing is written.
//  3. For an absent live key, the bytes of the backup go to a temporary key
//     of this restore and token, with the check of the size and the checksum.
//     The staged bytes are read and checked again before any write to the live
//     key. Bytes that differ stop the restore with ErrCorrupt, delete only the
//     temporary key, and write nothing to the live key.
//  4. The claim is checked, then the live key is read again, then the checked
//     bytes go to the live key. A store that refuses the write because the key
//     exists is not trusted: the live key is read once more, and it must hold
//     the bytes of the manifest.
//
// The restore does not rely on a conditional write of the store, but one gap
// stays on a store that ignores If-None-Match: a writer that creates the live
// key between the second read in step 4 and the write is not seen, and the
// restore replaces its bytes. Maintenance mode stops every other writer
// before the copy steps run, and the fence stops a holder that lost its claim.
// The claim can also expire between its check and the write. The lease bounds
// that gap, and the next holder writes the same checked bytes.
func (s *RestoreService) copyCheckedKey(
	ctx context.Context,
	in restoreInput,
	fence durable.StepFence,
	ref ManifestBlob,
) error {
	absent, err := s.liveKeyIsAbsent(ctx, in, fence, ref)
	if err != nil || !absent {
		return err
	}

	tmp, err := s.stageTemp(ctx, in.ID, fence.Token, ref)
	if errors.Is(err, ErrCorrupt) {
		return s.failWithEvent(ctx, in, fence, changedObjectAuditObject(in, ref.Key), err)
	}

	if err != nil {
		return err
	}

	// A failure from here on removes the temporary key. A failed delete leaves
	// it to the cleanup step.
	err = s.writeStaged(ctx, in, fence, ref, tmp)
	if delErr := s.blobs.Delete(ctx, tmp); delErr != nil {
		s.logger.WarnContext(ctx, "temporary restore blob was not deleted", slog.String("restore_id", in.ID.String()))
	}

	return err
}

// writeStaged checks the staged bytes at tmp, checks the claim, reads the live
// key again, and writes the staged bytes to the live key.
func (s *RestoreService) writeStaged(
	ctx context.Context, in restoreInput, fence durable.StepFence, ref ManifestBlob, tmp blob.Key,
) error {
	live, err := blob.ParseKey(ref.Key)
	if err != nil {
		return fmt.Errorf("restore blob key %q: %w", ref.Key, err)
	}

	// The check comes before the write, so that the restore never writes bytes
	// that it knows to be bad. A read error is not corruption: the step retries.
	if stagedErr := s.verifyObject(ctx, tmp, ref, "staged copy of blob"); stagedErr != nil {
		if !errors.Is(stagedErr, ErrCorrupt) {
			return stagedErr
		}

		return s.failWithEvent(ctx, in, fence, stagedDiffersAuditObject(in, ref.Key), stagedErr)
	}

	// The write changes a store that the fence does not guard, so the claim
	// is checked just before it. A holder that lost its claim writes nothing.
	if fenceErr := s.live.CheckRestoreFence(ctx, fence, in.ID); fenceErr != nil {
		return fmt.Errorf("check the claim before the write of blob %q: %w", ref.Key, fenceErr)
	}

	// Defense in depth: a store that ignores If-None-Match does not refuse a
	// write to a key that exists. The key is read again here, after the copy
	// and the claim check, so that the gap to the write is one read and one
	// write.
	absent, err := s.liveKeyIsAbsent(ctx, in, fence, ref)
	if err != nil || !absent {
		return err
	}

	putErr := s.putChecked(ctx, copyFrom{store: s.blobs, key: tmp, target: false}, live, ref)

	switch {
	case putErr == nil:
		return nil
	case errors.Is(putErr, blob.ErrExists):
		return s.settleExisting(ctx, in, fence, ref)
	case errors.Is(putErr, ErrCorrupt):
		// The staged bytes passed their check, so the backup is good and the
		// live store changed the bytes.
		differs := fmt.Errorf("%w: %w", &LiveBlobDiffersError{Key: ref.Key, Backup: in.BackupID}, putErr)

		return s.failWithEvent(ctx, in, fence, writtenDiffersAuditObject(in, ref.Key), differs)
	default:
		return putErr
	}
}

// liveKeyIsAbsent reads the live key of ref and reports whether the copy goes
// on. It reports true when the key is absent. It reports false with no error
// when the key holds the bytes of the manifest, so there is nothing to write.
// Other bytes stop the restore as corrupt, with the audit event of the
// refusal: a restore never writes over a live blob. Any other error, for
// example a throttled store, returns as it is.
func (s *RestoreService) liveKeyIsAbsent(
	ctx context.Context, in restoreInput, fence durable.StepFence, ref ManifestBlob,
) (bool, error) {
	verifyErr := s.verifyLiveBlob(ctx, ref)

	switch {
	case verifyErr == nil:
		return false, nil
	case isNotFound(verifyErr):
		return true, nil
	case errors.Is(verifyErr, ErrCorrupt):
		return false, s.refuseDifferingBlob(ctx, in, fence, ref, verifyErr)
	default:
		return false, verifyErr
	}
}

// settleExisting resolves a write that the store refused because the live key
// exists. The key must hold the bytes of the manifest. Only a read that gives
// ErrCorrupt stops the restore as corrupt: any other error, for example a
// throttled store, returns as it is, so that the step retries and no event
// says that bytes differ.
func (s *RestoreService) settleExisting(
	ctx context.Context, in restoreInput, fence durable.StepFence, ref ManifestBlob,
) error {
	verifyErr := s.verifyLiveBlob(ctx, ref)

	switch {
	case verifyErr == nil:
		return nil
	case errors.Is(verifyErr, ErrCorrupt):
		return s.refuseDifferingBlob(ctx, in, fence, ref, verifyErr)
	default:
		return verifyErr
	}
}

// refuseDifferingBlob stops the restore at a live key whose bytes differ from
// the manifest. See failWithEvent.
func (s *RestoreService) refuseDifferingBlob(
	ctx context.Context, in restoreInput, fence durable.StepFence, ref ManifestBlob, cause error,
) error {
	refusal := fmt.Errorf("%w: %w", &LiveBlobDiffersError{Key: ref.Key, Backup: in.BackupID}, cause)

	return s.failWithEvent(ctx, in, fence, differingBlobAuditObject(in, ref.Key), refusal)
}

// failWithEvent stores object as an audit event of the restore under the fence,
// and returns cause, which wraps ErrCorrupt. It fails closed: when the event
// cannot be stored, the restore is refused all the same, and the error of the
// store is joined. A lost claim or a cancel stops the step instead.
func (s *RestoreService) failWithEvent(
	ctx context.Context, in restoreInput, fence durable.StepFence, object string, cause error,
) error {
	recordErr := s.live.RecordRestoreEvent(ctx, fence, in.ID, object)
	if recordErr == nil {
		return cause
	}

	if errors.Is(recordErr, durable.ErrClaimLost) || errors.Is(recordErr, durable.ErrCanceled) {
		return recordErr
	}

	return errors.Join(cause, fmt.Errorf("record the audit event of restore %s: %w", in.ID, recordErr))
}

// stageTemp copies the object of ref from the backup to the temporary key of
// the restore id and the claim token, with the check of its size and its
// checksum, and returns the key. A failed check deletes only the temporary
// key. A live key is never deleted.
func (s *RestoreService) stageTemp(ctx context.Context, id RestoreID, token int64, ref ManifestBlob) (blob.Key, error) {
	tmp, err := tempKey(id, token, ref.Key)
	if err != nil {
		return "", err
	}

	// The temporary key belongs to this token only: a key that an earlier
	// try of the same claim left goes first.
	if clearErr := s.blobs.Delete(ctx, tmp); clearErr != nil {
		return "", fmt.Errorf("clear the temporary key of blob %q: %w", ref.Key, clearErr)
	}

	source, err := blob.ParseKey("blobs/" + ref.Key)
	if err != nil {
		return "", fmt.Errorf("restore blob key %q: %w", ref.Key, err)
	}

	if putErr := s.putChecked(ctx, copyFrom{store: s.target, key: source, target: true}, tmp, ref); putErr != nil {
		return "", errors.Join(putErr, s.blobs.Delete(ctx, tmp))
	}

	return tmp, nil
}

// copyFrom names the source of one copy: a store, a key in it, and whether
// the store is the backup target, where a missing object is an incomplete
// backup.
type copyFrom struct {
	store  blob.Store
	key    blob.Key
	target bool
}

// putChecked puts the object of from under dst of the live store while it
// checks the size and the MD5 of ref. It reports ErrCorrupt on a mismatch
// and deletes nothing: the caller deletes a temporary key.
func (s *RestoreService) putChecked(ctx context.Context, from copyFrom, dst blob.Key, ref ManifestBlob) error {
	check, err := newObjectCheck(ref.Key, blobWant(ref))
	if err != nil {
		return err
	}

	reader, err := from.store.Get(ctx, from.key)
	if err != nil {
		if isNotFound(err) && from.target {
			return &MissingObjectError{Key: from.key}
		}

		return fmt.Errorf("read blob %q: %w", ref.Key, err)
	}

	putErr := s.blobs.Put(ctx, dst, io.TeeReader(reader, check))
	closeErr := reader.Close()

	if putErr != nil {
		return fmt.Errorf("copy blob %q: %w", ref.Key, putErr)
	}

	if closeErr != nil {
		return fmt.Errorf("close blob %q: %w", ref.Key, closeErr)
	}

	verifyErr := check.verify(ref.Key)
	if verifyErr != nil && from.target {
		return &objectDiffersError{detail: verifyErr, key: from.key}
	}

	return verifyErr
}

// checkNamedBlobs checks that the live store holds each blob that the
// restored data names, and copies a missing one again from the backup. A
// deleter that stalled across the restore can have deleted one.
func (s *RestoreService) checkNamedBlobs(
	ctx context.Context, in restoreInput, fence durable.StepFence, manifest checkedManifest,
) error {
	if err := s.copyBlobs(ctx, in, fence, manifest); err != nil {
		return fmt.Errorf("check the blobs of restore %s: %w", in.ID, err)
	}

	return nil
}

// deleteTempKeys deletes the temporary blob keys of restore id and of each
// restore whose row ended. The keys of a restore with no row stay: another
// installation can share the store.
func (s *RestoreService) deleteTempKeys(ctx context.Context, id RestoreID) error {
	objects, err := listObjects(ctx, s.blobs, tempKeyPrefix)
	if err != nil {
		return fmt.Errorf("list the temporary blobs of restore %s: %w", id, err)
	}

	ended := map[RestoreID]bool{id: true}

	for _, obj := range objects {
		key := obj.Key.String()

		// Defense in depth: List filters by the prefix, but a store whose
		// List matches a plain string prefix returns other keys too. This
		// check stays so that the cleanup never deletes a live key.
		rest, ok := strings.CutPrefix(key, tempKeyPrefix+"/")
		if !ok {
			continue
		}

		owner, _, ok := strings.Cut(rest, "/")
		if !ok {
			continue
		}

		restore, err := ParseRestoreID(owner)
		if err != nil {
			continue
		}

		if _, known := ended[restore]; !known {
			ended[restore] = s.restoreEnded(ctx, restore)
		}

		if !ended[restore] {
			continue
		}

		if err := s.blobs.Delete(ctx, obj.Key); err != nil {
			return fmt.Errorf("delete a temporary blob of restore %s: %w", restore, err)
		}
	}

	return nil
}

// restoreEnded reports whether the row of restore id exists and ended. A
// row that cannot be read counts as running: its keys stay.
func (s *RestoreService) restoreEnded(ctx context.Context, id RestoreID) bool {
	record, err := s.live.GetRestore(ctx, id)
	if err != nil {
		return false
	}

	return record.State == RestoreSucceeded || record.State == RestoreFailed
}

// manifestBlobs converts the blob references of a summary to manifest entries.
func manifestBlobs(refs []BlobRef) []ManifestBlob {
	out := make([]ManifestBlob, 0, len(refs))

	for _, ref := range refs {
		out = append(out, ManifestBlob{Key: ref.Key, Size: ref.Size, MD5: "", Sealed: ref.Sealed})
	}

	return out
}
