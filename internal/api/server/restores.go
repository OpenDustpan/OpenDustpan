package server

// Restore routes of the installation API (ADR 38 decision 1): start a
// restore, list the restores this installation ran, read one restore with its
// manifest, and cancel a restore before its swap.
//
// POST /api/dustpan/v1/restores starts a restore in the background and
// answers 202 with the restore ID. The body names the backup ID from the
// configured target, whether to check only, and whether to cancel active
// work. Only one restore runs at a time; a second start answers 409. A worker
// of any instance runs the restore, and any instance answers its state. GET
// /api/dustpan/v1/restores lists the rows of the restores table, newest
// first. GET /api/dustpan/v1/restores/{id} answers the state (checking,
// applying, succeeded or failed) and, when the restore succeeded, the
// manifest of the restored backup. The backup taken before the apply appears
// in GET and List only after the service takes it.
//
// POST /api/dustpan/v1/restores/{id}/cancel stops a restore before its swap
// and answers 202. A restore that a cancel already stopped answers 202 again.
// A restore that swapped the data answers 409 with restore.swapped, a restore
// that ended answers 409 with restore.ended, and an unknown ID answers 404.
//
// All four need the action server:restore on the installation (@server).
// The backup comes only from the restore service the server was wired with:
// no request field, header or query value sets the target.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/admit"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/setting"
)

// The paths of the restore routes.
const (
	restoresPath      = "/api/dustpan/v1/restores"
	restorePath       = "/api/dustpan/v1/restores/{id}"
	restoreCancelPath = "/api/dustpan/v1/restores/{id}/cancel"
)

// maxRestoreBodyBytes bounds the start-restore body, which holds only the
// backup ID with the check-only and force flags.
const maxRestoreBodyBytes = 4 << 10

// startRestoreRequest asks for one restore: the backup ID from the configured
// target, whether to check only, and whether to cancel active work first.
type startRestoreRequest struct {
	BackupID  string `json:"backupID"`
	CheckOnly bool   `json:"checkOnly"`
	Force     bool   `json:"force"`
}

// startRestoreResponse answers a started restore: its ID. The restore runs
// in the background; poll GET /api/dustpan/v1/restores/{id} until it leaves
// checking and applying, then read the backup taken before it there. The 202
// never names a pre-backup ID: the service takes that backup only after the
// checks pass, so a failed check must not name a backup that was never taken.
type startRestoreResponse struct {
	ID       string               `json:"id"`
	Warnings []restoreWarningJSON `json:"warnings"`
	// MissingBlobLimit is the effective bound on missing live blobs.
	MissingBlobLimit missingBlobLimitJSON `json:"missingBlobLimit"`
}

// missingBlobLimitJSON is the bound on the live blobs that the backup before
// a restore may find missing. The restore stops before it changes live data
// when the count of missing blobs is above count, or when its share of the
// blobs that the live data names is above percent and the count is above
// percentAbove. No setting changes the bound.
type missingBlobLimitJSON struct {
	Count        int `json:"count"`
	Percent      int `json:"percent"`
	PercentAbove int `json:"percentAbove"`
}

// blobFindingsJSON is what a backup found at the live blobs that its data
// names: the counts, the first 10 keys in key order, and the first 100 files,
// lost state first. keys and files are never null.
type blobFindingsJSON struct {
	Named   int      `json:"named"`
	Missing int      `json:"missing"`
	Damaged int      `json:"damaged"`
	Keys    []string `json:"keys"`
	// Files names each file with what it holds and the unit, the job or the
	// release that it belongs to.
	Files []backup.LiveFile `json:"files"`
}

// restoreWarningJSON is one warning of a restore. The code is stable, so a
// client can test it and show its own text. The restore goes on after a
// warning.
type restoreWarningJSON struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// devDataJSON states the dev data of a restore: the removal of a restore that
// ran, or, for a check-only restore, the removal that it would make. It names
// no token, no session ID and no more than the report holds.
type devDataJSON struct {
	// Principals is the number of dev principals.
	Principals int64 `json:"principals"`
	// Classes is the count of each class of removed rows.
	Classes map[string]int64 `json:"classes"`
}

// restoreSummaryJSON is one row of the restores table. Times are UTC in RFC
// 3339 with nanoseconds. EndedAt and Error stay empty while the restore runs.
// PreBackupID stays empty when the restore stopped before the apply, as with
// a check-only restore.
type restoreSummaryJSON struct {
	ID          string `json:"id"`
	State       string `json:"state"`
	BackupID    string `json:"backupID"`
	PreBackupID string `json:"preBackupID,omitempty"`
	RequestedBy string `json:"requestedBy"`
	StartedAt   string `json:"startedAt"`
	EndedAt     string `json:"endedAt,omitempty"`
	Error       string `json:"error,omitempty"`
	// ErrorCode is the catalog code of the refusal that ended the restore,
	// when it has one.
	ErrorCode string `json:"errorCode,omitempty"`
	// Warnings is always a list, empty when the restore has none.
	Warnings []restoreWarningJSON `json:"warnings"`
}

// listRestoresResponse lists the restores this installation ran, newest first.
type listRestoresResponse struct {
	Restores []restoreSummaryJSON `json:"restores"`
}

// unprovenKeyJSON is a key-encryption key that a restore could not prove, with
// the count of the item keys that it wraps.
type unprovenKeyJSON struct {
	WrapperID string `json:"wrapperID"`
	ItemKeys  int64  `json:"itemKeys"`
}

// getRestoreResponse answers one restore: its row and, when the restore
// succeeded, the manifest of the restored backup.
type getRestoreResponse struct {
	ID          string `json:"id"`
	State       string `json:"state"`
	BackupID    string `json:"backupID"`
	PreBackupID string `json:"preBackupID,omitempty"`
	RequestedBy string `json:"requestedBy"`
	StartedAt   string `json:"startedAt"`
	EndedAt     string `json:"endedAt,omitempty"`
	Error       string `json:"error,omitempty"`
	// ErrorCode is the catalog code of the refusal that ended the restore,
	// when it has one.
	ErrorCode string           `json:"errorCode,omitempty"`
	Manifest  *backup.Manifest `json:"manifest,omitempty"`
	// Warnings is always a list, empty when the restore has none.
	Warnings []restoreWarningJSON `json:"warnings"`
	// DevData is set when the restore found or removed dev data.
	DevData *devDataJSON `json:"devData,omitempty"`
	// PreBackupFound is set when the backup before the restore found live
	// blobs missing or damaged.
	PreBackupFound *blobFindingsJSON `json:"preBackupFound,omitempty"`
	// NotHeld is set when the restored backup holds no copy of some blobs
	// that its data names. The restore leaves those live keys as they are.
	NotHeld *blobFindingsJSON `json:"notHeld,omitempty"`
	// UnprovenKey is set when the restore could not open a key of the backup
	// with the key-encryption key of the server, because the backup holds no
	// copy of any key that it wraps.
	UnprovenKey *unprovenKeyJSON `json:"unprovenKey,omitempty"`
	// Jobs is set when the restore ended a job of the backup or keeps a
	// workspace locked.
	Jobs *restoredJobsJSON `json:"jobs,omitempty"`
	// LeftOutJobs is set when the restored backup left out the body of ended
	// jobs, because the server of the backup could not read it.
	LeftOutJobs *backup.LeftOutJobs `json:"leftOutJobs,omitempty"`
	// HeldUnits lists the first 500 unit IDs with an open change hold at the swap.
	HeldUnits []string `json:"heldUnits,omitempty"`
	// MoreHeldUnits is true when the swap found more held units.
	MoreHeldUnits bool `json:"moreHeldUnits,omitempty"`
	// Runners is set when the restore changed a runner or a join token of the
	// backup, or brought back active ones into an empty installation.
	Runners *restoredRunnersJSON `json:"runners,omitempty"`
	// Shreds is set when the restore purged or redacted content again, or
	// stopped a record of the backup.
	Shreds *restoredShredsJSON `json:"shreds,omitempty"`
	// IssuerKeys is set when the restore changed a signing key of the OIDC
	// issuer, or brought back keys that sign into an empty installation.
	IssuerKeys *restoredIssuerKeysJSON `json:"issuerKeys,omitempty"`
	// Notifications is set when notifications waited at the time of the backup.
	// The restore ended them, so the server does not send them again.
	Notifications *endedNotificationsJSON `json:"notifications,omitempty"`
	// Retractions is set when somebody retracted a profile revision of the
	// backup after it. The restore keeps the revision retracted, or names it.
	Retractions *retractionChangesJSON `json:"retractions,omitempty"`
	// MissingBlobLimit is the effective bound on missing live blobs.
	MissingBlobLimit missingBlobLimitJSON `json:"missingBlobLimit"`
	// Cleanup is the count of cleanup tries that waited for a lock on the
	// old data, with the effective limit and the reason of the last wait.
	Cleanup restoreCleanupJSON `json:"cleanup"`
}

// restoredJobsJSON counts what a restore did with the jobs of the backup that
// had not ended. The audit log names each job and each workspace.
type restoredJobsJSON struct {
	// Canceled counts the jobs that the restore ended as canceled: their change
	// did not begin.
	Canceled int64 `json:"canceled"`
	// Failed counts the jobs that the restore ended as failed: their change
	// began, or a runner had them.
	Failed int64 `json:"failed"`
	// LockedWorkspaces counts the workspaces that stay locked until a person
	// examines them. It includes the locks of earlier restores.
	LockedWorkspaces int64 `json:"lockedWorkspaces"`
}

// retractionChangesJSON says what a restore did with the profile revisions that
// somebody retracted after the backup.
type retractionChangesJSON struct {
	// Kept counts the revisions that stay retracted.
	Kept int64 `json:"kept"`
	// ChangedReplacements counts the revisions of kept whose replacement differs
	// from the one before the restore.
	ChangedReplacements int64 `json:"changedReplacements"`
	// RefusedTags counts the tags that name a revision of kept. The server
	// refuses each one until a person moves it.
	RefusedTags int64 `json:"refusedTags"`
	// OtherDocuments counts the revisions that are not retracted now, because
	// the backup holds another document with the same number.
	OtherDocuments int64 `json:"otherDocuments"`
	// Revisions names the first 100 of the revisions. The ones that are not
	// retracted come first.
	Revisions []retractionChangeJSON `json:"revisions"`
}

// retractionChangeJSON is one profile revision that somebody retracted after the
// backup.
type retractionChangeJSON struct {
	Namespace string `json:"namespace"`
	ProfileID string `json:"profile"`
	Profile   string `json:"profileName"`
	Revision  int64  `json:"revision"`
	// RevisionBefore is the number that the same document had before the
	// restore. It is absent when the number is the same.
	RevisionBefore int64 `json:"revisionBefore,omitempty"`
	// Retracted is false when the backup holds another document with this
	// number, so the restore did not retract it.
	Retracted bool `json:"retracted"`
	// Newest is true when each open of the profile reads this revision.
	Newest bool `json:"newest"`
	// Replacement is absent when the profile has no other revision that is not
	// retracted.
	Replacement int64 `json:"replacement,omitempty"`
	// ReplacementChanged is true when the replacement differs from
	// replacementBefore, the one before the restore.
	ReplacementChanged bool  `json:"replacementChanged"`
	ReplacementBefore  int64 `json:"replacementBefore,omitempty"`
	// Tags holds the tags that name the revision. The server refuses them.
	Tags []string `json:"tags,omitempty"`
}

// endedNotificationsJSON counts the notifications of the backup that waited and
// that a restore ended.
type endedNotificationsJSON struct {
	// WaitingDeliveries counts the deliveries that waited for an attempt. They
	// are skipped now.
	WaitingDeliveries int64 `json:"waitingDeliveries"`
	// UnroutedNotifications counts the notifications that had no delivery yet.
	// They get none.
	UnroutedNotifications int64 `json:"unroutedNotifications"`
}

// restoredRunnersJSON counts what a restore did with the runners and the join
// tokens of the backup. The audit log names each runner and each token of the
// first four counts by its ID.
type restoredRunnersJSON struct {
	// RetiredRunners counts the runners that the backup holds active and that
	// the restore left retired.
	RetiredRunners int64 `json:"retiredRunners"`
	// KeptRunnerKeys counts the runners that kept the key that they had before
	// the restore, which is not the key in the backup.
	KeptRunnerKeys int64 `json:"keptRunnerKeys"`
	// DrainingRunners counts the runners that were drained after the backup and
	// that the restore left drained.
	DrainingRunners int64 `json:"drainingRunners"`
	// EndedJoinTokens counts the join tokens that the backup holds open and
	// that the restore left used or revoked.
	EndedJoinTokens int64 `json:"endedJoinTokens"`
	// ActiveRunners and OpenJoinTokens count what a restore into an empty
	// installation brought back active. Both are 0 for every other restore.
	ActiveRunners  int64 `json:"activeRunners"`
	OpenJoinTokens int64 `json:"openJoinTokens"`
}

// restoredShredsJSON counts what a restore did with the records of the purges
// and the redactions. The audit log has one entry for each of them.
type restoredShredsJSON struct {
	// PurgedUnits counts the stacks and the workspaces that the restore purged
	// again.
	PurgedUnits int64 `json:"purgedUnits"`
	// RedactedItems counts the file sets, plans and log versions that the
	// restore redacted again.
	RedactedItems int64 `json:"redactedItems"`
	// StoppedRecords counts the records of a backup that name content which this
	// installation did not remove, and the records that had no shred target
	// already. The server removes nothing for them.
	StoppedRecords int64 `json:"stoppedRecords"`
}

// restoredIssuerKeysJSON counts what a restore did with the signing keys of the
// OIDC issuer of the namespaces. The audit log names the namespaces and the IDs
// of the keys.
type restoredIssuerKeysJSON struct {
	// EndedKeys counts the keys of the backup that came back retired or deleted.
	EndedKeys int64 `json:"endedKeys"`
	// KeptKeys counts the keys from before the restore that stay, and that the
	// backup holds in another state or not at all.
	KeptKeys int64 `json:"keptKeys"`
	// NewKeyNamespaces counts the namespaces that the restore left with no key
	// that signs. Each gets new keys, and its clouds must read them.
	NewKeyNamespaces int64 `json:"newKeyNamespaces"`
	// ActiveKeys counts the active and the next keys that a restore into an
	// empty installation brought back.
	ActiveKeys int64 `json:"activeKeys"`
}

// restoreCleanupJSON states the waits of the cleanup of a restore for a lock
// on the old data. At limit waits the restore ends failed, and the restored
// data stays live. LastWait is empty while no try waited.
type restoreCleanupJSON struct {
	Deferrals int    `json:"deferrals"`
	Limit     int    `json:"limit"`
	LastWait  string `json:"lastWait,omitempty"`
}

// startRestore starts a restore in the background and answers 202 with its
// ID. A second start while one runs answers 409. The caller needs
// server:restore; whether the restore replaces the access tables depends on
// server:restore-access, which only the site administrator holds. Without it
// the restore keeps the current access tables. The entry below records the
// request; the restore service writes the surviving entry after the swap,
// because the swap replaces audit_entries from the backup.
func (h *Handler) startRestore(
	w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object,
) {
	ctx := r.Context()

	if h.restores == nil {
		h.auditRefusedRestore(r, p, "", errNoBackupTarget)
		h.writeError(ctx, w, errNoBackupTarget)

		return
	}

	req, err := parseStartRestoreRequest(w, r)
	if err != nil {
		// The entry names no backup: the body is not valid, so its ID is
		// text of the caller that no check accepted.
		h.auditRefusedRestore(r, p, "", err)
		h.writeError(ctx, w, err)

		return
	}

	// A restore is a durable operation that a worker runs: with no worker,
	// the start answers 503 before it stores anything.
	if admitErr := admit.Start(ctx, h.workers); admitErr != nil {
		h.auditRefusedRestore(r, p, req.BackupID, admitErr)
		h.writeError(ctx, w, admitErr)

		return
	}

	id := backup.MintRestoreID()
	keepAccess := !canReplaceAccess(ctx, h, p)

	// The entry records the decision of canReplaceAccess, not a claim about
	// the swap: the swap writes its own entry with the result.
	callerAccess := "the caller holds server:restore-access"
	if keepAccess {
		callerAccess = "the caller lacks server:restore-access"
	}

	startErr := h.restores.Start(ctx, id, backup.RestoreRequest{
		BackupID:         backup.ID(req.BackupID),
		PreBackupID:      "",
		CheckOnly:        req.CheckOnly,
		Force:            req.Force,
		RequestedBy:      p.Subject,
		KeepAccessTables: keepAccess,
	})
	if startErr != nil {
		startErr = h.refineRestoreStartError(ctx, startErr)
		h.auditRefusedRestore(r, p, req.BackupID, startErr)
		h.writeError(ctx, w, startErr)

		return
	}

	h.appendServerChange(r, p, serverChange{
		at:      time.Now().UTC(),
		action:  identity.ActionServerRestore,
		object:  restoreAuditObject(id.String(), req.BackupID, callerAccess, h.requestSettingText(ctx)),
		outcome: audit.OutcomeSuccess,
	})

	// The warnings that the kinds decide are on the row from the start.
	warnings := []restoreWarningJSON{}

	if record, getErr := h.restores.Get(ctx, id); getErr == nil {
		warnings = warningsJSON(record)
	}

	h.writeJSON(ctx, w, http.StatusAccepted, startRestoreResponse{
		ID: id.String(), Warnings: warnings, MissingBlobLimit: missingBlobLimit(),
	})
}

// auditRefusedRestore writes the entry of a refused restore start. backupID
// is empty when the request holds no valid backup ID: the entry then names no
// backup. A refusal of the request (4xx) has the outcome denied, and a failure
// of the server (5xx) has the outcome failure. The reason is the fixed text of
// the answer, so the entry holds no pointer text, no object key and no driver
// text.
func (h *Handler) auditRefusedRestore(r *http.Request, p identity.Principal, backupID string, err error) {
	refusal := classify(err)
	if coded, ok := errors.AsType[*codedError](err); ok {
		refusal = fail(coded.status, coded.message)
	}

	outcome := audit.OutcomeDenied
	if refusal.status >= http.StatusInternalServerError {
		outcome = audit.OutcomeFailure
	}

	object := "restore refused"

	// Defense in depth: the callers pass an ID that parseStartRestoreRequest
	// accepted, or none. This check stays so that a new caller cannot put text
	// of the request in the entry. It does not rely on the parse of the body.
	if _, parseErr := backup.ParseID(backupID); backupID != "" && parseErr == nil {
		object = "restore of backup " + backupID + " refused"
	}

	h.appendServerChangeReason(r, p, serverChange{
		at:      time.Now().UTC(),
		action:  identity.ActionServerRestore,
		object:  object,
		outcome: outcome,
	}, refusal.message)
}

// canReplaceAccess reports whether p may replace the access tables in a
// restore: the authorizer allows server:restore-access on the installation.
// A denied action means the restore keeps the access tables; any other
// authorizer failure denies the replace, so the restore keeps them too.
func canReplaceAccess(
	ctx context.Context, h *Handler, p identity.Principal,
) bool {
	if h.authz == nil {
		return false
	}

	if err := h.authz.Authorize(ctx, p, identity.ActionServerRestoreAccess, identity.ServerObject()); err != nil {
		return false
	}

	return true
}

// requestSettingText says what the server read of the restore access setting
// at the request. It is a fact about the request. The swap can see another
// value, and the entry of the swap records that one. A value that is not true
// or false is not copied into the entry.
func (h *Handler) requestSettingText(ctx context.Context) string {
	if h.settings == nil {
		return backup.SettingRestoreAccessTables + " was not read at the request: the server keeps no settings"
	}

	item, err := h.settings.Effective(ctx, setting.InstallationScope(), backup.SettingRestoreAccessTables)
	if err != nil {
		return backup.SettingRestoreAccessTables + " was not read at the request: the read failed"
	}

	switch item.Value {
	case "true", "false":
		return backup.SettingRestoreAccessTables + " was " + item.Value + " at the request"
	default:
		return backup.SettingRestoreAccessTables + " had a value at the request that is not true or false"
	}
}

// restoreAuditObject names the request of one restore for its audit entry. It
// records that the server accepted the request, whether the caller holds
// server:restore-access, and the value of the restore access setting that the
// server read at the request. It does not claim what the swap does to the
// access tables: a caller without the action replaces them when the setting is
// on at the swap, and the entry of the swap records the value at the swap.
func restoreAuditObject(restoreID, backupID, callerAccess, settingAtRequest string) string {
	return "restore " + restoreID + " of backup " + backupID + " requested (" + callerAccess + "); " +
		settingAtRequest + "; the swap entry records the value at the swap"
}

// parseStartRestoreRequest decodes the start body: the whole body must be one
// JSON value with a backup ID and no other field. The target is never a
// request field (ADR 30 decision 9): an unknown field such as target answers
// 400 instead of being silently ignored.
func parseStartRestoreRequest(w http.ResponseWriter, r *http.Request) (startRestoreRequest, error) {
	body, err := readBodyUpTo(w, r, maxRestoreBodyBytes, errInvalidBody)
	if err != nil {
		return startRestoreRequest{}, err
	}

	var req startRestoreRequest

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&req); err != nil {
		return startRestoreRequest{}, errInvalidBody
	}

	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return startRestoreRequest{}, errInvalidBody
	}

	if strings.TrimSpace(req.BackupID) == "" {
		return startRestoreRequest{}, errInvalidBody
	}

	req.BackupID = strings.TrimSpace(req.BackupID)

	// A restore of an ID that is not a backup ID can never succeed, so the
	// route refuses it before the restore service makes a restore row.
	if _, err := backup.ParseID(req.BackupID); err != nil {
		return startRestoreRequest{}, err
	}

	return req, nil
}

// listRestores answers every restore row, newest first.
func (h *Handler) listRestores(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	if h.restores == nil {
		h.writeError(ctx, w, errNoBackupTarget)

		return
	}

	records, err := h.restores.List(ctx)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	summaries := make([]restoreSummaryJSON, 0, len(records))
	for i := range records {
		summaries = append(summaries, summarizeRestore(records[i]))
	}

	h.writeJSON(ctx, w, http.StatusOK, listRestoresResponse{Restores: summaries})
}

// getRestore answers one restore: its state and, when the restore succeeded,
// the manifest of the restored backup. A missing restore answers 404.
func (h *Handler) getRestore(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	if h.restores == nil {
		h.writeError(ctx, w, errNoBackupTarget)

		return
	}

	id := backup.RestoreID(r.PathValue("id"))

	record, err := h.restores.Get(ctx, id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	doc, err := restoreAnswerOf(record)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if record.State != backup.RestoreSucceeded {
		h.writeJSON(ctx, w, http.StatusOK, doc)

		return
	}

	manifest, err := h.restores.ReadManifest(ctx, record.BackupID)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	doc.Manifest = &manifest

	h.writeJSON(ctx, w, http.StatusOK, doc)
}

// restoreAnswerOf renders one restore row with no manifest.
func restoreAnswerOf(record backup.RestoreRecord) (getRestoreResponse, error) {
	cleanup, err := cleanupOf(record)
	if err != nil {
		return getRestoreResponse{}, err
	}

	var held []string
	var more bool

	if r := record.DevReport; r != nil {
		held, more = r.HeldUnits, r.MoreHeldUnits
		if !changehold.KnownUnitIDs(held, backup.MaxHeldUnits) || (more && len(held) != backup.MaxHeldUnits) {
			return getRestoreResponse{}, fmt.Errorf("stored held units of restore %s: %w", record.ID, backup.ErrCorrupt)
		}
	}

	doc := getRestoreResponse{
		ID:          record.ID.String(),
		State:       string(record.State),
		BackupID:    record.BackupID.String(),
		PreBackupID: "",
		RequestedBy: record.RequestedBy,
		StartedAt:   formatBackupTime(record.StartedAt),
		EndedAt:     "",
		Error:       record.Error,
		ErrorCode:   errorCodeOf(record),
		Manifest:    nil,
		Warnings:    warningsJSON(record),
		DevData:     devDataOf(record),

		PreBackupFound:   preBackupFoundOf(record),
		NotHeld:          notHeldOf(record),
		Jobs:             restoredJobsOf(record),
		LeftOutJobs:      leftOutJobsOf(record),
		UnprovenKey:      unprovenKeyOf(record),
		HeldUnits:        held,
		MoreHeldUnits:    more,
		Runners:          restoredRunnersOf(record),
		Shreds:           restoredShredsOf(record),
		IssuerKeys:       restoredIssuerKeysOf(record),
		Notifications:    endedNotificationsOf(record),
		Retractions:      retractionChangesOf(record),
		MissingBlobLimit: missingBlobLimit(),
		Cleanup:          cleanup,
	}

	if record.PreBackupID != "" {
		doc.PreBackupID = record.PreBackupID.String()
	}

	if !record.EndedAt.IsZero() {
		doc.EndedAt = formatBackupTime(record.EndedAt)
	}

	return doc, nil
}

// summarizeRestore renders one restore row for the list.
func summarizeRestore(record backup.RestoreRecord) restoreSummaryJSON {
	doc := restoreSummaryJSON{
		ID:          record.ID.String(),
		State:       string(record.State),
		BackupID:    record.BackupID.String(),
		PreBackupID: "",
		RequestedBy: record.RequestedBy,
		StartedAt:   formatBackupTime(record.StartedAt),
		EndedAt:     "",
		Error:       record.Error,
		ErrorCode:   errorCodeOf(record),
		Warnings:    warningsJSON(record),
	}

	if record.PreBackupID != "" {
		doc.PreBackupID = record.PreBackupID.String()
	}

	if !record.EndedAt.IsZero() {
		doc.EndedAt = formatBackupTime(record.EndedAt)
	}

	return doc
}

// cleanupOf renders the cleanup waits of a restore row with the effective
// limit. It returns backup.ErrCorrupt for a stored wait reason that holds a
// byte that is not printable ASCII.
func cleanupOf(record backup.RestoreRecord) (restoreCleanupJSON, error) {
	// Defense in depth: the store refuses such a reason when it writes it;
	// this check stays so that a damaged row or a row of another version
	// never sends a control, separator or bidi character to a client. The
	// escape of the JSON encoder does not rely on it.
	for i := range len(record.CleanupWait) {
		if c := record.CleanupWait[i]; c < 0x20 || c > 0x7e {
			return restoreCleanupJSON{},
				fmt.Errorf("stored cleanup wait of restore %s: %w", record.ID, backup.ErrCorrupt)
		}
	}

	return restoreCleanupJSON{
		Deferrals: record.CleanupDeferrals,
		Limit:     backup.MaxCleanupDeferrals,
		LastWait:  record.CleanupWait,
	}, nil
}

// warningsJSON renders the warnings of a restore row as a list that is never
// nil.
func warningsJSON(record backup.RestoreRecord) []restoreWarningJSON {
	warnings := record.Warnings()
	out := make([]restoreWarningJSON, 0, len(warnings))

	for _, w := range warnings {
		out = append(out, restoreWarningJSON{Code: string(w.Code), Text: w.Text})
	}

	return out
}

// devDataOf renders the dev data of a restore row, or nil when the row holds
// no report that names dev data.
func devDataOf(record backup.RestoreRecord) *devDataJSON {
	if record.DevReport == nil || !record.DevReport.HasDev() {
		return nil
	}

	classes := make(map[string]int64, len(record.DevReport.Classes))

	for class, n := range record.DevReport.Classes {
		if n > 0 {
			classes[string(class)] = n
		}
	}

	return &devDataJSON{Principals: record.DevReport.Classes[backup.RemovedPrincipals], Classes: classes}
}

// errorCodeOf returns the catalog code of the refusal that ended the restore
// of record, or an empty string. The code comes from a stored row, so it is
// checked against the codes that a restore writes. A row from another
// version or a changed report can hold any string: an unknown code answers
// the generic catalog code, and the stored string is never shown.
func errorCodeOf(record backup.RestoreRecord) string {
	// A step that stopped before the checks has its own recovery code.
	// The maintenance answer still names the hold on the installation.
	if record.DataUnchecked && record.State == backup.RestoreFailed {
		if record.DevReport != nil && record.DevReport.ErrorCode == backup.CodeDataNotChecked {
			return errcode.RestoreDataNotChecked
		}

		return errcode.RestoreDataUnchecked
	}

	if record.DevReport == nil || record.DevReport.ErrorCode == "" {
		return ""
	}

	if !slices.Contains(backup.RestoreErrorCodes(), record.DevReport.ErrorCode) {
		return errcode.ServerInternal
	}

	return string(record.DevReport.ErrorCode)
}

// missingBlobLimit returns the effective bound on missing live blobs.
func missingBlobLimit() missingBlobLimitJSON {
	limit := backup.EffectiveMissingBlobLimit()

	return missingBlobLimitJSON{Count: limit.Count, Percent: limit.Percent, PercentAbove: limit.PercentAbove}
}

// preBackupFoundOf renders what the backup before the restore of record found
// at the live blobs, or nil when it found none.
func preBackupFoundOf(record backup.RestoreRecord) *blobFindingsJSON {
	if record.DevReport == nil {
		return nil
	}

	return findingsJSON(record.DevReport.PreBackupFound)
}

// notHeldOf renders the blobs that the restored backup of record holds no
// copy of, or nil when it holds every blob that its data names.
func notHeldOf(record backup.RestoreRecord) *blobFindingsJSON {
	if record.DevReport == nil {
		return nil
	}

	return findingsJSON(record.DevReport.NotHeld)
}

// unprovenKeyOf renders the key-encryption key that the restore of record could
// not prove, or nil when it proved the key.
func unprovenKeyOf(record backup.RestoreRecord) *unprovenKeyJSON {
	if record.DevReport == nil || record.DevReport.UnprovenKey == nil {
		return nil
	}

	key := record.DevReport.UnprovenKey

	return &unprovenKeyJSON{WrapperID: key.WrapperID, ItemKeys: key.ItemKeys}
}

// restoredJobsOf renders what the restore of record did with the jobs of the
// backup, or nil when it ended no job and keeps no workspace locked.
func restoredJobsOf(record backup.RestoreRecord) *restoredJobsJSON {
	if record.DevReport == nil || record.DevReport.Jobs == nil || record.DevReport.Jobs.Empty() {
		return nil
	}

	out := restoredJobsJSON(*record.DevReport.Jobs)

	return &out
}

// leftOutJobsOf returns the ended jobs whose body the restored backup of record
// left out, or nil when it left out none.
func leftOutJobsOf(record backup.RestoreRecord) *backup.LeftOutJobs {
	if record.DevReport == nil || record.DevReport.LeftOutJobs == nil {
		return nil
	}

	return record.DevReport.LeftOutJobs.Pointer()
}

// retractionChangesOf renders the retracted profile revisions of the restore of
// record, or nil when there were none.
func retractionChangesOf(record backup.RestoreRecord) *retractionChangesJSON {
	if record.DevReport == nil || record.DevReport.Retractions == nil || record.DevReport.Retractions.Empty() {
		return nil
	}

	changes := record.DevReport.Retractions
	out := retractionChangesJSON{
		Kept: changes.Kept, ChangedReplacements: changes.ChangedReplacements, RefusedTags: changes.RefusedTags,
		OtherDocuments: changes.OtherDocuments, Revisions: make([]retractionChangeJSON, 0, len(changes.Revisions)),
	}

	for i := range changes.Revisions {
		out.Revisions = append(out.Revisions, retractionChangeJSON(changes.Revisions[i]))
	}

	return &out
}

// endedNotificationsOf renders the notifications that the restore of record
// ended, or nil when it ended none.
func endedNotificationsOf(record backup.RestoreRecord) *endedNotificationsJSON {
	if record.DevReport == nil || record.DevReport.Notifications == nil || record.DevReport.Notifications.Empty() {
		return nil
	}

	out := endedNotificationsJSON(*record.DevReport.Notifications)

	return &out
}

// restoredRunnersOf renders what the restore of record did with the runners and
// the join tokens of the backup, or nil when it did nothing with them.
func restoredRunnersOf(record backup.RestoreRecord) *restoredRunnersJSON {
	if record.DevReport == nil || record.DevReport.Runners == nil || record.DevReport.Runners.Empty() {
		return nil
	}

	out := restoredRunnersJSON(*record.DevReport.Runners)

	return &out
}

// restoredShredsOf renders what the restore of record purged and redacted
// again, or nil when it did neither and stopped no record.
func restoredShredsOf(record backup.RestoreRecord) *restoredShredsJSON {
	if record.DevReport == nil || record.DevReport.Shreds == nil || record.DevReport.Shreds.Empty() {
		return nil
	}

	out := restoredShredsJSON(*record.DevReport.Shreds)

	return &out
}

// restoredIssuerKeysOf renders what the restore of record did with the signing
// keys of the OIDC issuer, or nil when it did nothing with them.
func restoredIssuerKeysOf(record backup.RestoreRecord) *restoredIssuerKeysJSON {
	if record.DevReport == nil || record.DevReport.IssuerKeys == nil || record.DevReport.IssuerKeys.Empty() {
		return nil
	}

	out := restoredIssuerKeysJSON(*record.DevReport.IssuerKeys)

	return &out
}

// findingsJSON renders found, or nil when found is nil or names no blob.
func findingsJSON(found *backup.BlobFindings) *blobFindingsJSON {
	if found == nil || found.Empty() {
		return nil
	}

	keys := make([]string, 0, len(found.Keys))
	keys = append(keys, found.Keys...)

	files := make([]backup.LiveFile, 0, len(found.Files))
	files = append(files, found.Files...)

	return &blobFindingsJSON{
		Named: found.Named, Missing: found.Missing, Damaged: found.Damaged, Keys: keys, Files: files,
	}
}

// cancelRestoreResponse answers an accepted cancel: the ID of the restore.
// Poll GET /api/dustpan/v1/restores/{id} until the restore leaves checking
// and applying.
type cancelRestoreResponse struct {
	ID string `json:"id"`
}

// cancelRestore stops a restore before its swap and answers 202. It writes an
// audit entry for each cancel that names a valid restore ID: success for an
// accepted cancel, failure for a refused one.
func (h *Handler) cancelRestore(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	if h.restores == nil {
		h.writeError(ctx, w, errNoBackupTarget)

		return
	}

	// The ID must match the pattern of the restore IDs. An ID that cannot
	// exist answers as an unknown restore, before any read.
	id, err := backup.ParseRestoreID(r.PathValue("id"))
	if err != nil {
		h.writeError(ctx, w, backup.ErrRestoreNotFound)

		return
	}

	cancelErr := h.restores.Cancel(ctx, id)

	outcome := audit.OutcomeSuccess
	if cancelErr != nil {
		outcome = audit.OutcomeFailure
	}

	if !errors.Is(cancelErr, backup.ErrRestoreNotFound) {
		h.appendServerChange(r, p, serverChange{
			at:      time.Now().UTC(),
			action:  identity.ActionServerRestore,
			object:  "cancel of restore " + id.String(),
			outcome: outcome,
		})
	}

	switch {
	case cancelErr == nil:
		h.writeJSON(ctx, w, http.StatusAccepted, cancelRestoreResponse{ID: id.String()})
	case errors.Is(cancelErr, backup.ErrRestoreSwapped):
		h.writeCoded(ctx, w, failCoded(http.StatusConflict, backup.ErrRestoreSwapped.Error(),
			errcode.RestoreSwapped, errcode.Identifier("restore", id.String())))
	case errors.Is(cancelErr, backup.ErrRestoreNotRunning):
		h.writeCoded(ctx, w, failCoded(http.StatusConflict, backup.ErrRestoreNotRunning.Error(),
			errcode.RestoreEnded, errcode.Identifier("restore", id.String())))
	default:
		h.writeError(ctx, w, cancelErr)
	}
}
