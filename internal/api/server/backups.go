package server

// Backup routes of the installation API (ADR 30 decision 9): start a backup,
// list the backups this installation made, read one backup with its
// manifest, and check a backup in the configured target.
//
// POST /api/dustpan/v1/backups starts a backup in the background and answers
// 202 with the ID. Only one backup runs at a time; a second start answers 409.
// GET /api/dustpan/v1/backups lists the rows of the backups table, newest
// first. GET /api/dustpan/v1/backups/{id} answers the state (running,
// succeeded or failed) and, when the backup succeeded, the manifest.
//
// All four need the action server:backup on the installation (@server). The
// target comes only from the backup service the server was wired with: no
// request field, header or query value sets it.

import (
	"context"
	"errors"
	"net/http"
	"time"

	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
)

// The paths of the backup routes.
const (
	backupsPath     = "/api/dustpan/v1/backups"
	backupPath      = "/api/dustpan/v1/backups/{id}"
	backupCheckPath = "/api/dustpan/v1/backups/{id}/check"
)

// errNoBackupTarget reports a backup route on a server with no backup target.
// The target is a server setting (--backup-target), so without it no backup
// can run.
var errNoBackupTarget = errors.New("no backup target is configured")

// backupIDPrefix prefixes every backup ID the routes mint.
const backupIDPrefix = "bkp-"

// startBackupResponse answers a started backup: its ID. The backup runs in
// the background; poll GET /api/dustpan/v1/backups/{id} until it leaves
// running.
type startBackupResponse struct {
	ID string `json:"id"`
}

// backupSummaryJSON is one row of the backups table: the backups this
// installation made. Times are UTC in RFC 3339 with nanoseconds. EndedAt and
// Error stay empty while the backup runs.
type backupSummaryJSON struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	StartedAt string `json:"startedAt"`
	EndedAt   string `json:"endedAt,omitempty"`
	Target    string `json:"target"`
	Error     string `json:"error,omitempty"`
}

// listBackupsResponse lists the backups this installation made, newest first.
type listBackupsResponse struct {
	Backups []backupSummaryJSON `json:"backups"`
}

// getBackupResponse answers one backup: its row and, when the backup
// succeeded, the manifest the backup wrote last. UnverifiedKeyLimit is the
// bound on the unverified keys of a backup as this server applies it.
// UnverifiedKeyCount is the count of the unverified keys of the manifest, and
// 0 for a backup without one. NotHeld is set when the backup holds no copy of
// some blobs that its data names: only a backup before a restore can have it.
type getBackupResponse struct {
	ExpiryCount        int64             `json:"expiryCount"`
	LivingExpiryCount  int64             `json:"livingExpiryCount"`
	ID                 string            `json:"id"`
	State              string            `json:"state"`
	StartedAt          string            `json:"startedAt"`
	EndedAt            string            `json:"endedAt,omitempty"`
	Target             string            `json:"target"`
	Error              string            `json:"error,omitempty"`
	Manifest           *backup.Manifest  `json:"manifest,omitempty"`
	NotHeld            *blobFindingsJSON `json:"notHeld,omitempty"`
	UnverifiedKeyLimit int               `json:"unverifiedKeyLimit"`
	UnverifiedKeyCount int               `json:"unverifiedKeyCount"`
}

// startBackup starts a backup in the background and answers 202 with its ID.
// A second start while one runs answers 409.
func (h *Handler) startBackup(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	if h.backups == nil {
		h.writeError(ctx, w, errNoBackupTarget)

		return
	}

	if !h.admitStart(ctx, w) {
		return
	}

	id := backup.ID(ident.NewID(backupIDPrefix))

	if err := h.backups.Start(ctx, id); err != nil {
		h.writeError(ctx, w, h.refineBackupStartError(ctx, err))

		return
	}

	h.writeJSON(ctx, w, http.StatusAccepted, startBackupResponse{ID: id.String()})
}

// listBackups answers every backup row, newest first.
func (h *Handler) listBackups(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	if h.backups == nil {
		h.writeError(ctx, w, errNoBackupTarget)

		return
	}

	records, err := h.backups.List(ctx)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	summaries := make([]backupSummaryJSON, 0, len(records))
	for i := range records {
		summaries = append(summaries, summarizeBackup(records[i]))
	}

	h.writeJSON(ctx, w, http.StatusOK, listBackupsResponse{Backups: summaries})
}

// getBackup answers one backup: its state and, when the backup succeeded,
// the manifest. A missing backup answers 404.
func (h *Handler) getBackup(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	if h.backups == nil {
		h.writeError(ctx, w, errNoBackupTarget)

		return
	}

	id := backup.ID(r.PathValue("id"))

	record, expiries, err := h.backups.Status(ctx, id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	doc := getBackupResponse{
		ExpiryCount:        int64(expiries.Expiries),
		LivingExpiryCount:  int64(expiries.Living),
		ID:                 record.ID.String(),
		State:              string(record.State),
		StartedAt:          formatBackupTime(record.StartedAt),
		EndedAt:            "",
		Target:             record.Target,
		Error:              record.Error,
		Manifest:           nil,
		NotHeld:            nil,
		UnverifiedKeyLimit: h.backups.UnverifiedKeyLimit(),
		UnverifiedKeyCount: 0,
	}

	if !record.EndedAt.IsZero() {
		doc.EndedAt = formatBackupTime(record.EndedAt)
	}

	if record.State != backup.StateSucceeded {
		h.writeJSON(ctx, w, http.StatusOK, doc)

		return
	}

	manifest, notHeld, err := h.readHeld(ctx, id)
	if errors.Is(err, backup.ErrCorrupt) {
		// The stored manifest is missing, cut or of another format. The
		// answer gives the cause that the check route gives, so the caller
		// can act without a second request.
		h.writeCoded(ctx, w, failCoded(http.StatusConflict, denials.Clean(err.Error(), maxCauseBytes),
			errcode.BackupCorrupt, errcode.Identifier("backup", id.String())))

		return
	}

	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	doc.Manifest = &manifest
	doc.NotHeld = findingsJSON(&notHeld)
	doc.UnverifiedKeyCount = len(manifest.Unverified)

	h.writeJSON(ctx, w, http.StatusOK, doc)
}

// readHeld returns the manifest of backup id, and the blobs that its data names
// and that the backup holds no copy of.
func (h *Handler) readHeld(ctx context.Context, id backup.ID) (backup.Manifest, backup.BlobFindings, error) {
	manifest, err := h.backups.ReadManifest(ctx, id)
	if err != nil {
		return backup.Manifest{}, backup.BlobFindings{}, err
	}

	notHeld, err := h.backups.NotHeld(ctx, manifest)
	if err != nil {
		return backup.Manifest{}, backup.BlobFindings{}, err
	}

	return manifest, notHeld, nil
}

// maxCauseBytes is the largest length, in bytes, of the cause of a corrupt
// backup in an answer.
const maxCauseBytes = 512

// summarizeBackup renders one backup row for the list.
func summarizeBackup(record backup.Record) backupSummaryJSON {
	doc := backupSummaryJSON{
		ID:        record.ID.String(),
		State:     string(record.State),
		StartedAt: formatBackupTime(record.StartedAt),
		EndedAt:   "",
		Target:    record.Target,
		Error:     record.Error,
	}

	if !record.EndedAt.IsZero() {
		doc.EndedAt = formatBackupTime(record.EndedAt)
	}

	return doc
}

// formatBackupTime answers t in UTC in RFC 3339 with nanoseconds, the wire
// form of backup times.
func formatBackupTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// checkBackupResponse answers the backup check: whether the configured
// target holds every object the manifest names with the recorded size.
// Complete is false with the first missing or short object in Error. NotHeld
// is set for a backup before a restore that holds no copy of some blobs that its
// data names, because that backup found them missing or damaged. Such a backup
// is not complete and has no Error, because no object of it is broken. A
// restore does not read this answer: it can still restore such a backup.
type checkBackupResponse struct {
	ExpiryCount       int64             `json:"expiryCount"`
	LivingExpiryCount int64             `json:"livingExpiryCount"`
	ID                string            `json:"id"`
	Complete          bool              `json:"complete"`
	Error             string            `json:"error,omitempty"`
	NotHeld           *blobFindingsJSON `json:"notHeld,omitempty"`
	// LeftOutJobs names the ended jobs whose body the backup left out, because
	// the server could not read it. The backup restores without the body.
	LeftOutJobs *backup.LeftOutJobs `json:"leftOutJobs,omitempty"`
}

// checkBackup checks the backup in the configured target and answers the
// result. The server reads the target, not the command (ADR 39). A complete
// backup answers 200 with complete true. A backup the target holds
// incompletely answers 200 with complete false and the first missing or
// short object by key, so the command prints it and exits 1. An ID with no
// backup row answers 404 like GET /api/dustpan/v1/backups/{id}: callers can
// tell unknown from corrupt. A malformed ID answers 400. A storage failure
// answers 500.
func (h *Handler) checkBackup(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	if h.backups == nil {
		h.writeError(ctx, w, errNoBackupTarget)

		return
	}

	id, err := backup.ParseID(r.PathValue("id"))
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	record, expiries, err := h.backups.Status(ctx, id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// A backup that runs or failed holds no live pointer. Say that, and do not
	// report the backup as corrupt. The state is the state of the record that
	// Status returned, so the check has one read.
	if err = record.RequireSucceeded(); err != nil {
		if errors.Is(err, backup.ErrStillRunning) || errors.Is(err, backup.ErrEndedFailed) {
			h.writeJSON(ctx, w, http.StatusOK, checkBackupResponse{
				ExpiryCount:       int64(expiries.Expiries),
				LivingExpiryCount: int64(expiries.Living),
				ID:                id.String(),
				Complete:          false,
				Error:             err.Error(),
				NotHeld:           nil,
				LeftOutJobs:       nil,
			})

			return
		}

		h.writeError(ctx, w, err)

		return
	}

	left, err := h.backups.Check(ctx, id)
	if err != nil {
		if errors.Is(err, backup.ErrCorrupt) {
			h.writeJSON(ctx, w, http.StatusOK, checkBackupResponse{
				ExpiryCount:       int64(expiries.Expiries),
				LivingExpiryCount: int64(expiries.Living),
				ID:                id.String(),
				Complete:          false,
				Error:             err.Error(),
				NotHeld:           nil,
				LeftOutJobs:       nil,
			})

			return
		}

		h.writeError(ctx, w, err)

		return
	}

	h.writeGoodCheck(ctx, w, &goodCheck{id: id, expiries: expiries, left: left})
}

// goodCheck is a backup whose objects are all good.
type goodCheck struct {
	id       backup.ID
	expiries durable.ExpiryCounts
	// left names the ended jobs whose body the backup left out.
	left backup.LeftOutJobs
}

// writeGoodCheck writes the check answer of the backup c, whose objects are all
// good. The backup is complete when it also holds each blob that its data names.
func (h *Handler) writeGoodCheck(ctx context.Context, w http.ResponseWriter, c *goodCheck) {
	_, notHeld, err := h.readHeld(ctx, c.id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, checkBackupResponse{
		ExpiryCount:       int64(c.expiries.Expiries),
		LivingExpiryCount: int64(c.expiries.Living),
		ID:                c.id.String(),
		Complete:          notHeld.Empty(),
		Error:             "",
		NotHeld:           findingsJSON(&notHeld),
		LeftOutJobs:       c.left.Pointer(),
	})
}

// refineBackupStartError gives the 409 of a refused backup start the ID of
// the running backup, so that the caller can read its state instead of
// starting again. Only a refusal with ErrAlreadyRunning gets the code
// backup.already-running. A refusal for a running restore keeps the plain 409:
// the backup routes need server:backup only, and the ID of a restore is for
// the holders of server:restore. When the registry shows no running backup,
// for example because it ended after the refusal, or the read fails, the
// answer stays the plain 409 of the sentinel. Any other error passes through.
func (h *Handler) refineBackupStartError(ctx context.Context, err error) error {
	if errors.Is(err, backup.ErrAlreadyRunning) && h.backups != nil {
		return h.runningBackupError(ctx, err)
	}

	return err
}

// refineRestoreStartError gives the 409 of a refused restore start the ID of
// the running restore. Only a refusal with ErrRestoreRunning gets the code
// restore.already-running. A refusal for a running backup keeps its own
// answer: the restore routes need server:restore only, and the ID of a backup
// is for the holders of server:backup. The other rules are the ones of
// refineBackupStartError.
func (h *Handler) refineRestoreStartError(ctx context.Context, err error) error {
	if errors.Is(err, backup.ErrRestoreRunning) && h.restores != nil {
		return h.runningRestoreError(ctx, err)
	}

	return err
}

// runningBackupError returns the coded 409 that names the running backup, or
// err when no backup runs or the list fails.
func (h *Handler) runningBackupError(ctx context.Context, err error) error {
	records, listErr := h.backups.List(ctx)
	if listErr != nil {
		return err
	}

	for i := range records {
		if records[i].State != backup.StateRunning {
			continue
		}

		id := records[i].ID.String()

		return &codedError{
			status: http.StatusConflict, code: errcode.BackupAlreadyRunning,
			message: "a backup is already running: the server continues backup " + id +
				": read its state with GET /api/dustpan/v1/backups/" + id,
			args: []errcode.Value{errcode.Identifier("backup", id)},
		}
	}

	return err
}

// runningRestoreError returns the coded 409 that names the running restore,
// or err when no restore runs or the list fails.
func (h *Handler) runningRestoreError(ctx context.Context, err error) error {
	records, listErr := h.restores.List(ctx)
	if listErr != nil {
		return err
	}

	for i := range records {
		if records[i].State != backup.RestoreChecking && records[i].State != backup.RestoreApplying {
			continue
		}

		id := records[i].ID.String()

		return &codedError{
			status: http.StatusConflict, code: errcode.RestoreAlreadyRunning,
			message: "a restore is already running: the server continues restore " + id +
				": read its state with GET /api/dustpan/v1/restores/" + id,
			args: []errcode.Value{errcode.Identifier("restore", id)},
		}
	}

	return err
}
