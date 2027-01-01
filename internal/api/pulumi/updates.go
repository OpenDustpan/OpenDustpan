package pulumi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/holdername"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/stackchange"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

const (
	// updateTokenScheme is the Authorization scheme the Pulumi CLI uses for
	// the lease token that authorizes writes to a running update. It replaces
	// the access token on the renew, event and complete routes.
	updateTokenScheme = "update-token "
	// maxEventBatchBytes bounds one engine event batch. The CLI streams small
	// batches, so this is generous; larger bodies answer 413.
	maxEventBatchBytes = 8 << 20
	// gitHeadKey is the key of the create body environment that holds the
	// commit the CLI reports. The CLI omits it outside a Git working tree.
	gitHeadKey = "git.head"
)

// updateProgramMetadata holds the part of the create body metadata this
// server reads: the environment the CLI reports, which names the code the
// update runs.
type updateProgramMetadata struct {
	Environment map[string]string `json:"environment"`
}

// updateProgramOptions holds the create body option this server reads:
// whether the update is a dry run.
type updateProgramOptions struct {
	DryRun bool `json:"dryRun"`
}

// updateProgramRequest is the part of the CLI's create body this server
// reads: whether the update is a dry run, and the commit the CLI reports in
// its metadata. The CLI runs the preview phase of `up`, `refresh` and
// `destroy` with the real kind and dry run set, so the kind alone does not
// say whether an update changes state. Every other field is ignored.
type updateProgramRequest struct {
	Metadata updateProgramMetadata `json:"metadata"`
	Options  updateProgramOptions  `json:"options"`
}

// updateProgramResponse answers a create: the opaque ID of the update.
type updateProgramResponse struct {
	UpdateID string `json:"updateID"`
}

// startUpdateResponse answers a start: the stack version the update produces,
// the lease token its client must present on every later write, and the
// journal version the update saves its state with. Zero means checkpoints.
type startUpdateResponse struct {
	TokenExpiration int64  `json:"tokenExpiration,omitempty"`
	Token           string `json:"token,omitempty"`
	Version         int    `json:"version"`
	JournalVersion  int    `json:"journalVersion"`
}

// renewLeaseRequest asks to extend an update's lease by Duration seconds.
type renewLeaseRequest struct {
	Duration int `json:"duration"`
}

// renewLeaseResponse answers a renewal. Renewal keeps the token, and the
// server stores only its digest, so the answer echoes the presented token.
type renewLeaseResponse struct {
	TokenExpiration int64  `json:"tokenExpiration,omitempty"`
	Token           string `json:"token"`
}

// completeUpdateRequest ends an update with the status its client reports.
// Outputs and secrets providers are ignored in milestone 1.
type completeUpdateRequest struct {
	Status string `json:"status"`
}

// checkpointRequest is the whole checkpoint the CLI saves during an update:
// the deployment in the schema named by version, with its features. Without
// the delta capability the CLI sends no sequence number, so every write
// replaces the last one.
type checkpointRequest struct {
	IsInvalid  bool            `json:"isInvalid"`
	Version    int             `json:"version"`
	Features   json.RawMessage `json:"features,omitempty"`
	Deployment json.RawMessage `json:"deployment,omitempty"`
}

// verbatimCheckpointRequest is the first save of an update with the delta
// capability: the whole deployment in the schema named by version, kept
// byte for byte, with the client's sequence number.
type verbatimCheckpointRequest struct {
	Version           int             `json:"version"`
	UntypedDeployment json.RawMessage `json:"untypedDeployment,omitempty"`
	// SequenceNumber counts the saves of the update from 1. Later deltas
	// name the next number.
	SequenceNumber int `json:"sequenceNumber"`
}

// deltaCheckpointRequest is a later save of an update with the delta
// capability: the edits that turn the last saved deployment into the new
// one, with the hash of the result and the next sequence number.
type deltaCheckpointRequest struct {
	Version         int             `json:"version"`
	CheckpointHash  string          `json:"checkpointHash"`
	SequenceNumber  int             `json:"sequenceNumber"`
	DeploymentDelta json.RawMessage `json:"deploymentDelta,omitempty"`
}

// saveCheckpointVerbatim stores the running update's checkpoint exactly as
// its client sent it, through the same blob-first path as saveCheckpoint.
// The sequence number makes retried saves idempotent. A sequence number below
// 1 answers 409 and saves nothing, so the CLI falls back to a full save.
func (h *Handler) saveCheckpointVerbatim(w http.ResponseWriter, r *http.Request, call LeaseCall) {
	serveBody(
		h,
		w,
		r,
		checkpointRoute(
			h,
			call.Starter,
			func(w http.ResponseWriter, req *verbatimCheckpointRequest) {
				h.storeCheckpointVerbatim(w, r, call, req)
			},
		),
	)
}

func (h *Handler) storeCheckpointVerbatim(
	w http.ResponseWriter, r *http.Request, call LeaseCall, req *verbatimCheckpointRequest,
) {
	ctx := r.Context()

	if req.SequenceNumber < 1 {
		h.writeError(ctx, w, fmt.Errorf("%w: checkpoint sequence %d", stack.ErrInvalidDelta, req.SequenceNumber))
		return
	}

	in := stack.CheckpointInput{
		Features:      nil,
		Deployment:    []byte(req.UntypedDeployment),
		SchemaVersion: req.Version,
		Sequence:      int64(req.SequenceNumber),
		Invalid:       false,
	}

	if err := h.updates.SaveCheckpoint(ctx, call.Ref, call.ID, call.Token, in); err != nil {
		h.writeLeaseError(w, r, leaseRefusal{call: call, request: leaseCheckpoint}, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, struct{}{})
}

// saveCheckpointDelta applies the edits in the request to the last saved
// checkpoint of the running update and stores the result, through the same
// blob-first path as saveCheckpoint. An invalid delta answers 409 and saves
// nothing, so the CLI falls back to a full verbatim save. A delta whose
// result is over the checkpoint size limit answers 409 too: the verbatim
// fallback then meets the normal limit.
func (h *Handler) saveCheckpointDelta(w http.ResponseWriter, r *http.Request, call LeaseCall) {
	serveBody(
		h,
		w,
		r,
		checkpointRoute(
			h,
			call.Starter,
			func(w http.ResponseWriter, req *deltaCheckpointRequest) { h.storeCheckpointDelta(w, r, call, req) },
		),
	)
}

func (h *Handler) storeCheckpointDelta(
	w http.ResponseWriter, r *http.Request, call LeaseCall, req *deltaCheckpointRequest,
) {
	ctx := r.Context()

	in := stack.DeltaInput{
		SchemaVersion: req.Version,
		Sequence:      int64(req.SequenceNumber),
		Hash:          req.CheckpointHash,
		Delta:         []byte(req.DeploymentDelta),
	}

	if err := h.updates.SaveCheckpointDelta(ctx, call.Ref, call.ID, call.Token, in); err != nil {
		h.writeLeaseError(w, r, leaseRefusal{call: call, request: leaseCheckpoint}, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, struct{}{})
}

// importStackRequest is one deployment as `stack import` sends it: the
// export shape with the schema version and the opaque deployment. The CLI
// may gzip the body.
type importStackRequest struct {
	Deployment json.RawMessage `json:"deployment,omitempty"`
	Version    int             `json:"version,omitempty"`
	Features   json.RawMessage `json:"features,omitempty"`
}

// importStackResponse answers an import with the ID of the import update.
// The server already ended the update; the CLI polls it until it ends.
type importStackResponse struct {
	UpdateID string `json:"updateId"` //nolint:tagliatelle // The Pulumi CLI's wire name; it must not change.
}

// updateResultEvent is one entry of the legacy event list. Engine events are
// write-only in milestone 1, so the list always stays empty.
type updateResultEvent struct{}

// importStack replaces the stack's state with the deployment the client
// sends, as `stack import` does. It runs as an update of kind import, so it
// shows in history and respects the stack lock: while another update runs it
// answers 409. The server always ends the update that it started. It records
// the caller as the creator of the import update. The import meets the gates
// of state.write with the operation kind state-import before the update starts.
// The gates read what the import changes in the state, and the store saves the
// state only over the state that the gates read.
func (h *Handler) importStack(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ref, ok := h.updateRef(w, r)
	if !ok {
		return
	}

	var lease *bodygate.Lease
	route := checkpointRoute(h, p.Subject, func(w http.ResponseWriter, req *importStackRequest) {
		h.storeImport(w, r, importCall{principal: p, object: obj, ref: ref, req: req, lease: lease})
	})
	route.start = func(open *bodygate.Lease) { lease = open }
	serveBody(h, w, r, route)
}

// importCall is one import with its decoded body.
type importCall struct {
	principal identity.Principal
	object    identity.Object
	ref       stack.Ref
	req       *importStackRequest
	lease     *bodygate.Lease
}

func (h *Handler) storeImport(w http.ResponseWriter, r *http.Request, call importCall) {
	ctx := r.Context()
	p, obj, req := call.principal, call.object, call.req

	features, err := stack.ParseFeatures(req.Features)
	if err != nil {
		h.writeStateError(w, r, p, obj, err)

		return
	}

	in := stack.CheckpointInput{
		Features:      features,
		Deployment:    req.Deployment,
		SchemaVersion: req.Version,
		Sequence:      0,
		Invalid:       false,
	}

	admitted, ok := h.admitChange(w, r, p, obj, changeCheck{
		check: checkImport(), lease: call.lease,
		read: func(reserve func(int64) error) (stackchange.Change, error) {
			return stackchange.Reader{States: h.updates, Ref: call.ref, Reserve: reserve}.Import(ctx, in)
		},
	})
	if !ok {
		return
	}

	defer admitted.release()

	u, err := h.importAdmitted(ctx, call.ref, p.Subject, in, admitted.change)
	if err != nil {
		h.writeStateError(w, r, p, obj, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, importStackResponse{UpdateID: u.ID.String()})
}

// restoreStackResponse answers a restore with the ID of the restore update.
// The server already ended the update; the caller reads it from history.
type restoreStackResponse struct {
	UpdateID string `json:"updateId"` //nolint:tagliatelle // The Pulumi CLI's wire name; it must not change.
}

// restoreStack copies the checkpoint of one stack version into a new update
// of kind restore, as the restore route does. It follows the rules of
// importStack: it meets the gates of state.write with the operation kind
// rollback before the update starts, the restore update shows in history with
// RestoredFrom set and
// respects the stack lock, answering 409 while another update runs. A version
// with no checkpoint answers 404. The version is a positive integer: any
// other value answers 400. The update records the subject of the caller as
// its creator. The end of the restore update and one audit entry of the kind
// change commit in one transaction: the entry names the caller, the stack, the
// version that the restore copied, the new version and, when the state.write
// gates wrote one, their decision record. A success also writes one info log
// line with the action, the unit and the principal and an empty released
// value, and never with the request path or query. The handler owns the
// logger through its Config.
func (h *Handler) restoreStack(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	ref, ok := h.updateRef(w, r)
	if !ok {
		return
	}

	version, err := stack.ParseStackVersion(r.PathValue("version"))
	if err != nil || version <= 0 {
		if err == nil {
			err = fmt.Errorf("%w: stack version %d", stack.ErrInvalidUpdate, version)
		}

		h.writeError(ctx, w, err)

		return
	}

	// A job writes the state that its own run made, so no job makes an older state
	// current, in any phase.
	//
	// Defense in depth: the stack service refuses a job too. This check does not
	// rely on it, or on the rule of job tokens.
	if p.ClaimsJob() {
		h.writeStateError(w, r, p, obj, fmt.Errorf("restore %s: %w", ref, stack.ErrJobNotOwn))

		return
	}

	admitted, ok := h.admitChange(w, r, p, obj, changeCheck{
		check: checkRestore(), lease: nil,
		read: func(reserve func(int64) error) (stackchange.Change, error) {
			return stackchange.Reader{States: h.updates, Ref: ref, Reserve: reserve}.Restore(ctx, version)
		},
	})
	if !ok {
		return
	}

	defer admitted.release()

	entry := restoreEntry(r, p, obj, admitted.record)

	u, err := h.restoreAdmitted(
		ctx,
		restoreCall{ref: ref, version: version, subject: p.Subject},
		entry,
		admitted.change,
	)
	if err != nil {
		h.writeStateError(w, r, p, obj, err)

		return
	}

	h.logger.InfoContext(
		ctx,
		"restore completed",
		slog.String("action", "restore"),
		slog.String("object", obj.String()),
		slog.String("principal", p.Subject),
		slog.String("released", ""),
	)

	h.writeJSON(ctx, w, http.StatusOK, restoreStackResponse{UpdateID: u.ID.String()})
}

// updateResults answers a get of one update. Engine events are write-only in
// milestone 1: the legacy shape cannot carry them, so the list stays empty.
type updateResults struct {
	Status string              `json:"status"`
	Events []updateResultEvent `json:"events"`
}

// updateInfo is one entry of the stack history. Previews never appear: the
// history holds started mutating updates only. RequestedBy is the subject of
// the principal that created the update, never a token. CheckpointBytes is 0
// when the update saved no checkpoint. LeaseExpiresAt is the lease expiry in
// Unix seconds while the update runs, and 0 once it ended. RestoredFrom is
// the stack version a restore copied, and 0 for any other update. EndTime is 0
// while the update has not ended.
type updateInfo struct {
	Result          string `json:"result"`
	Kind            string `json:"kind"`
	Version         int    `json:"version"`
	StartTime       int64  `json:"startTime"`
	EndTime         int64  `json:"endTime"`
	UpdateID        string `json:"updateID"`
	RequestedBy     string `json:"requestedBy"`
	CheckpointBytes int64  `json:"checkpointBytes"`
	LeaseExpiresAt  int64  `json:"leaseExpiresAt"`
	RestoredFrom    int64  `json:"restoredFrom"`
}

// historyResponse answers the stack history, newest first.
type historyResponse struct {
	Updates []updateInfo `json:"updates"`
}

// exportedDeployment is the stack's state as the CLI expects it: the schema
// version, the features that a CLI must know to read it, and the opaque
// deployment.
type exportedDeployment struct {
	Features   []string        `json:"features,omitempty"`
	Deployment json.RawMessage `json:"deployment,omitempty"`
	Version    int             `json:"version,omitempty"`
}

const (
	// emptyDeploymentVersion is the schema version answered for a stack with
	// no state: the version the CLI itself writes for new deployments.
	emptyDeploymentVersion = 3
	// nullDeployment is the deployment answered for a stack with no state.
	nullDeployment = "null"
)

// acceptedGitHead returns raw when it is a commit ID: exactly 40 or exactly
// 64 lowercase hexadecimal characters. Any other value returns the empty
// string, because a commit is extra information and the CLI omits it outside
// a Git working tree.
func acceptedGitHead(raw string) string {
	if len(raw) != 40 && len(raw) != 64 {
		return ""
	}

	for i := range len(raw) {
		c := raw[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}

	return raw
}

// createUpdateHandler returns the handler that creates an update of kind.
// The five kinds share this shape; each has its own route.
func (h *Handler) createUpdateHandler(kind stack.UpdateKind) RouteHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
		h.createUpdate(w, r, kind, p, obj)
	}
}

// createUpdate records a new update without locking the stack. The update
// records the subject of the caller as its creator. A create that is not a
// preview or a dry run meets the gates of state.write with the operation kind
// apply, refresh or destroy before the update exists.
func (h *Handler) createUpdate(
	w http.ResponseWriter, r *http.Request, kind stack.UpdateKind, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	ref, ok := h.updateRef(w, r)
	if !ok {
		return
	}

	body, ok := h.readBody(w, r)
	if !ok {
		return
	}

	var req updateProgramRequest

	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			h.writeInvalidBody(ctx, w)

			return
		}
	}

	// The gates and the store read the same plan, so a create that meets no
	// gate as a dry run is a dry run in the store too.
	plan := stack.Plan{
		Kind: kind, DryRun: req.Options.DryRun, CreatedBy: p.Subject, RestoredFrom: 0,
		// The commit is what the tool reported. It is never an authenticated
		// claim, and no decision may trust it. The check at the boundary keeps
		// a value that is not a commit ID out of the stored state.
		GitHead:   acceptedGitHead(req.Metadata.Environment[gitHeadKey]),
		GateBasis: "",
	}

	guarded, ok := h.guardUpdate(w, r, p, obj, plan)
	if !ok {
		return
	}

	plan.GateBasis = guarded.basis
	plan = plan.WithCreatedByPrincipalID(guarded.creatorID)

	u, err := h.updates.Create(ctx, ref, plan)
	if err != nil {
		h.writeStateError(w, r, p, obj, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, updateProgramResponse{UpdateID: u.ID.String()})
}

// startUpdate starts the update and hands out its lease. The request tags
// are ignored in milestone 1: they only annotate the stack. The journal version
// is negotiated from the CLI's User-Agent and its offer (ADR 43, decision 2).
func (h *Handler) startUpdate(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	ref, id, ok := h.updateTarget(w, r)
	if !ok {
		return
	}

	offer, ok := h.startOffer(w, r)
	if !ok {
		return
	}

	journal := h.journalVersionFor(r.UserAgent(), offer)

	// The parser checks the release length before it removes leading zeros.
	// Defense in depth: check the value to store even though StartBy checks
	// it too. An invalid version lets the update start without a CLI version.
	cliVersion := ""
	if v, known := cliVersionOf(r.UserAgent()); known && stack.ValidCLIVersion(v.String()) {
		cliVersion = v.String()
	}

	started, ok := h.startChecked(w, r, p, obj, updateStart{
		ref: ref, id: id, journal: int64(journal),
		by: stack.StartedBy{TokenID: p.TokenID, JobID: p.JobTokenID(), CLIVersion: cliVersion, GateRevision: ""},
	})
	if !ok {
		return
	}

	h.writeJSON(ctx, w, http.StatusOK, startUpdateResponse{
		TokenExpiration: started.Update.Lease.ExpiresAt.Unix(),
		Token:           started.Token.Reveal(),
		Version:         int(started.Update.Version),
		JournalVersion:  int(started.Update.JournalVersion),
	})
}

// journalVersionFor answers the journal version of a start. With journaling
// off, the CLI gets checkpoints whatever it offers, so the gate does not run.
func (h *Handler) journalVersionFor(userAgent string, offer startUpdateOffer) int {
	if h.disablePulumiJournaling {
		return 0
	}

	return negotiateJournalVersion(userAgent, offer.JournalVersion, h.supportedJournal)
}

// startOffer reads the start-update body. An empty body offers no journal
// version, because some clients send no body.
func (h *Handler) startOffer(w http.ResponseWriter, r *http.Request) (startUpdateOffer, bool) {
	var offer startUpdateOffer

	body, ok := h.readBody(w, r)
	if !ok {
		return offer, false
	}

	if len(bytes.TrimSpace(body)) == 0 {
		return offer, true
	}

	if err := json.Unmarshal(body, &offer); err != nil {
		h.writeInvalidBody(r.Context(), w)

		return offer, false
	}

	return offer, true
}

// renewLease extends the update's lease. The lease token arrives in the
// Authorization header, not in the deprecated body field.
func (h *Handler) renewLease(w http.ResponseWriter, r *http.Request, call LeaseCall) {
	ctx := r.Context()

	body, ok := h.readBody(w, r)
	if !ok {
		return
	}

	var req renewLeaseRequest

	if err := json.Unmarshal(body, &req); err != nil {
		h.writeInvalidBody(ctx, w)

		return
	}

	u, err := h.updates.Renew(ctx, call.Ref, call.ID, call.Token, time.Duration(req.Duration)*time.Second)
	if err != nil {
		h.writeLeaseError(w, r, leaseRefusal{call: call, request: leaseRenewal}, err)

		return
	}

	h.writeJSON(
		ctx,
		w,
		http.StatusOK,
		renewLeaseResponse{TokenExpiration: u.Lease.ExpiresAt.Unix(), Token: call.Token.Reveal()},
	)
}

// recordEvents stores a batch of engine events for the update. Retried
// events repeat their sequence and are stored once.
func (h *Handler) recordEvents(w http.ResponseWriter, r *http.Request, call LeaseCall) {
	serveBody(h, w, r, bodyRoute[[]stack.Event]{
		owner:    call.Starter,
		limit:    maxEventBatchBytes,
		tooLarge: stack.ErrTooLarge,
		decode:   decodeEvents,
		use:      func(w http.ResponseWriter, events []stack.Event) { h.storeEvents(w, r, call, events) },
		start:    nil,
	})
}

func (h *Handler) storeEvents(w http.ResponseWriter, r *http.Request, call LeaseCall, events []stack.Event) {
	ctx := r.Context()

	if err := h.updates.AppendEvents(ctx, call.Ref, call.ID, call.Token, events); err != nil {
		if errors.Is(err, stack.ErrItemKeyUnavailable) {
			h.auditItemKeyRefusal(r, call)
		}

		h.writeLeaseError(w, r, leaseRefusal{call: call, request: leaseEvents}, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, struct{}{})
}

// itemKeyRefusalReason is the reason of the audit entry of a refused event
// batch. It names no key and no value.
const itemKeyRefusalReason = "the item key of the update is shredded or missing: no event was stored"

// auditItemKeyRefusal writes a security entry with the outcome denied for an
// event batch that the server refused because the item key of the update is
// shredded or missing. The lease authorized the batch, so the entry names the
// creator and the access token of the update. The refusal stays when the
// entry is lost: a lost entry is logged and counted.
func (h *Handler) auditItemKeyRefusal(r *http.Request, call LeaseCall) {
	ctx := r.Context()

	obj, err := unitObject(call.Ref)
	if err != nil {
		h.failAudit(ctx)

		return
	}

	u, err := h.updates.Get(ctx, call.Ref, call.ID)
	if err != nil {
		h.failAudit(ctx)

		return
	}

	entry := requestEntry(r, leaseHolder(u), obj, auditDetail{
		at:         time.Now().UTC(),
		action:     string(identity.ActionUnitWrite),
		version:    call.ID.String(),
		valuePath:  "",
		valueCount: nil,
		kind:       audit.KindSecurity,
		outcome:    audit.OutcomeDenied,
	})
	entry.Reason = itemKeyRefusalReason

	if err := h.appendEntry(ctx, entry); err != nil {
		h.failAudit(ctx)
	}
}

// leaseHolder returns the principal that an audit entry of a lease request names: the
// creator, the access token and the job of the update. A lease request has no other
// caller. The principal authorizes nothing.
func leaseHolder(u stack.Update) identity.Principal {
	p := identity.Principal{
		Subject: u.CreatedBy, DisplayName: "", Admin: false, TokenID: u.TokenID, TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: u.JobID,
	}

	if u.JobID != "" {
		p.Credential = identity.CredentialJobToken
	}

	return p
}

// auditJobLeaseRefusal writes the denied entry of a job that may not use the lease of
// its update. The refusal stays when the entry is lost: a lost entry is logged and
// counted.
func (h *Handler) auditJobLeaseRefusal(r *http.Request, l leaseRefusal) {
	call := l.call
	ctx := r.Context()

	obj, err := unitObject(call.Ref)
	if err != nil {
		h.failAudit(ctx)

		return
	}

	// The recorder writes no entry without a subject, so an update with no creator is
	// a lost entry too.
	u, err := h.updates.Get(ctx, call.Ref, call.ID)
	if err != nil || u.CreatedBy == "" {
		h.failAudit(ctx)

		return
	}

	// The update keeps its creator, and not the starter of the job. The two can differ,
	// so the reason says what the subject is. The code keeps these refusals out of the
	// window of the refusals that the creator causes.
	// Each request kind has its own window so a renewal cannot hide a state write.
	// The recorder logs and counts an entry that it cannot write.
	h.guard.RecordVersion(ctx, r, leaseHolder(u), refusal.Denial{
		Action: identity.ActionUnitWrite,
		Object: obj,
		Reason: "refused " + string(l.request) + " on the job lease. " +
			"Here the subject is the creator of the update.",
		ReasonWithin: nil,
		Window:       0,
	}, refusal.VersionKey{
		Hint:    refusal.KeyHint{Code: "job_lease/" + string(l.request), ByClient: false},
		Version: call.ID.String(),
	})
}

// completeUpdate ends the update with the status its client reports.
// Repeating the status the update already ended with succeeds.
func (h *Handler) completeUpdate(w http.ResponseWriter, r *http.Request, call LeaseCall) {
	ctx := r.Context()

	body, ok := h.readBody(w, r)
	if !ok {
		return
	}

	var req completeUpdateRequest

	if err := json.Unmarshal(body, &req); err != nil {
		h.writeInvalidBody(ctx, w)

		return
	}

	status, err := stack.ParseCompletion(req.Status)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if _, err := h.updates.Complete(ctx, call.Ref, call.ID, call.Token, status); err != nil {
		h.writeLeaseError(w, r, leaseRefusal{call: call, request: leaseEnd}, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, struct{}{})
}

// cancelUpdate ends the update without its lease, as `pulumi cancel` does.
// It is the only way to release a stack whose client vanished. Canceling an
// already canceled update succeeds. The CLI authorizes with its access token,
// so this route needs no lease token. The cancel meets the gates of
// state.write with the operation kind unlock before it ends the update. A
// success writes one info log line with
// the action, the unit, the principal and the freed update ID, and never with
// the request path or query (ADR 28 decision 10, ADR 32 decision 7). The
// handler owns the logger through its Config.
func (h *Handler) cancelUpdate(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	ref, id, ok := h.updateTarget(w, r)
	if !ok {
		return
	}

	if p.ClaimsJob() {
		if _, own := h.ownUpdate(w, r, p, obj); !own {
			return
		}
	}

	if !h.guardStateWrite(w, r, p, obj, checkCancel()) {
		return
	}

	if _, err := h.updates.Cancel(changehold.WithPulumiCancel(ctx), ref, id); err != nil {
		h.writeStateError(w, r, p, obj, err)

		return
	}

	h.logger.InfoContext(
		ctx,
		"cancel completed",
		slog.String("action", "cancel"),
		slog.String("object", obj.String()),
		slog.String("principal", p.Subject),
		slog.String("released", id.String()),
	)

	h.writeJSON(ctx, w, http.StatusOK, struct{}{})
}

// saveCheckpoint stores the running update's checkpoint; the last write
// wins. The lease token in the Authorization header authorizes the write. A
// checkpoint over the size limit answers 413. The CLI may gzip the body. The
// limit bounds the whole wire body here; the domain bounds the deployment
// inside it, so a body just over the limit answers 413 here even when its
// deployment alone would fit.
func (h *Handler) saveCheckpoint(w http.ResponseWriter, r *http.Request, call LeaseCall) {
	serveBody(
		h,
		w,
		r,
		checkpointRoute(
			h,
			call.Starter,
			func(w http.ResponseWriter, req *checkpointRequest) { h.storeCheckpoint(w, r, call, req) },
		),
	)
}

func (h *Handler) storeCheckpoint(
	w http.ResponseWriter, r *http.Request, call LeaseCall, req *checkpointRequest,
) {
	ctx := r.Context()

	features, err := stack.ParseFeatures(req.Features)
	if err != nil {
		h.writeLeaseError(w, r, leaseRefusal{call: call, request: leaseCheckpoint}, err)

		return
	}

	in := stack.CheckpointInput{
		Features:      features,
		Deployment:    req.Deployment,
		SchemaVersion: req.Version,
		Sequence:      0,
		Invalid:       req.IsInvalid,
	}

	if err := h.updates.SaveCheckpoint(ctx, call.Ref, call.ID, call.Token, in); err != nil {
		h.writeLeaseError(w, r, leaseRefusal{call: call, request: leaseCheckpoint}, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, struct{}{})
}

// getUpdate returns one update: its status in the CLI's wire values.
func (h *Handler) getUpdate(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	ref, id, ok := h.updateTarget(w, r)
	if !ok {
		return
	}

	u, err := h.updates.Get(ctx, ref, id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, updateResults{Status: string(u.Status), Events: []updateResultEvent{}})
}

// listHistory returns the stack's started mutating updates, newest first.
func (h *Handler) listHistory(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	ref, ok := h.updateRef(w, r)
	if !ok {
		return
	}

	page, err := historyPage(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// A stack that does not exist answers as GET on the stack does: 404 with
	// the same body, not an empty list.
	if _, err = h.stacks.Get(ctx, ref); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	list, err := h.updates.History(ctx, ref, page)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	infos := make([]updateInfo, 0, len(list))
	for i := range list {
		infos = append(infos, updateInfo{
			Result:          updateResult(list[i].Status),
			Kind:            string(list[i].Kind),
			Version:         int(list[i].Version),
			StartTime:       list[i].StartedAt.Unix(),
			EndTime:         endTime(list[i]),
			UpdateID:        list[i].ID.String(),
			RequestedBy:     holdername.Name(ctx, list[i].CreatedBy, list[i].JobID),
			CheckpointBytes: list[i].CheckpointBytes,
			LeaseExpiresAt:  leaseExpiresAt(list[i]),
			RestoredFrom:    list[i].RestoredFrom,
		})
	}

	h.writeJSON(ctx, w, http.StatusOK, historyResponse{Updates: infos})
}

// exportStack returns the stack's latest checkpoint, or an empty deployment
// when the stack has no state yet. A preview needs the base snapshot before
// it runs, so this route serves it on every stack. The state of the service
// secrets provider names the stack as it is called now, also after a rename.
func (h *Handler) exportStack(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	ref, ok := h.updateRef(w, r)
	if !ok {
		return
	}

	cp, err := h.updates.Export(ctx, ref)
	if err != nil {
		if errors.Is(err, stack.ErrNoState) {
			h.writeJSON(ctx, w, http.StatusOK, exportedDeployment{
				Features:   nil,
				Deployment: json.RawMessage(nullDeployment),
				Version:    emptyDeploymentVersion,
			})

			return
		}

		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, exportedDeployment{
		Features:   cp.Features,
		Deployment: rebindSecretsProvider(cp.Deployment, ref),
		Version:    cp.SchemaVersion,
	})
}

// exportStackVersion returns the checkpoint of one stack version, as
// `stack export --version N` reads it. It answers 404 when version N does
// not exist or has no checkpoint, and never falls back to an older one. The
// state of the service secrets provider names the stack as it is called now.
func (h *Handler) exportStackVersion(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object,
) {
	ctx := r.Context()

	ref, ok := h.updateRef(w, r)
	if !ok {
		return
	}

	version, err := stack.ParseStackVersion(r.PathValue("version"))
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	cp, err := h.updates.ExportVersion(ctx, ref, version)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, exportedDeployment{
		Features:   cp.Features,
		Deployment: rebindSecretsProvider(cp.Deployment, ref),
		Version:    cp.SchemaVersion,
	})
}

// leaseExpiresAt returns the lease expiry of the update in Unix seconds
// while it runs, and 0 once it ended: a finished update holds no lease, so
// only the running update shows an expiry (ADR 28 decision 7). The token
// itself never leaves the start and renew answers.
func leaseExpiresAt(u stack.Update) int64 {
	if u.Status != stack.StatusRunning || u.Lease.ExpiresAt.IsZero() {
		return 0
	}

	return u.Lease.ExpiresAt.Unix()
}

// endTime returns the end time of the update in Unix seconds, and 0 while
// the update has not ended. The zero time.Time would give a large negative
// number, which the Pulumi CLI reads as a duration.
func endTime(u stack.Update) int64 {
	if u.EndedAt.IsZero() {
		return 0
	}

	return u.EndedAt.Unix()
}

// updateResult maps an update status to the history wire value. The wire
// type has no canceled value; a canceled update did not succeed, so it
// reports as failed.
func updateResult(status stack.UpdateStatus) string {
	switch status {
	case stack.StatusSucceeded:
		return "succeeded"
	case stack.StatusFailed, stack.StatusCanceled:
		return "failed"
	case stack.StatusRunning:
		return "in-progress"
	case stack.StatusNotStarted:
		return "not-started"
	}

	return "not-started"
}

// historyPage reads the pageSize and page query values. Absent values mean
// the domain default page.
func historyPage(r *http.Request) (stack.Page, error) {
	limit, err := queryNumber(r, "pageSize")
	if err != nil {
		return stack.Page{}, err
	}

	number, err := queryNumber(r, "page")
	if err != nil {
		return stack.Page{}, err
	}

	if limit == 0 || number == 0 {
		return stack.Page{Limit: limit, Offset: 0}, nil
	}

	return stack.Page{Limit: limit, Offset: (number - 1) * limit}, nil
}

// queryNumber parses one non-negative query value; absent means zero.
func queryNumber(r *http.Request, name string) (int, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return 0, nil
	}

	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%w: query %q=%q", stack.ErrInvalidUpdate, name, raw)
	}

	return n, nil
}

// updateRef parses the stack reference in the path values.
func (h *Handler) updateRef(w http.ResponseWriter, r *http.Request) (stack.Ref, bool) {
	ref, err := stack.ParseRef(r.PathValue("namespace"), r.PathValue("project"), r.PathValue("stack"))
	if err != nil {
		h.writeError(r.Context(), w, err)

		var zero stack.Ref

		return zero, false
	}

	return ref, true
}

// updateTarget parses the stack reference and update ID in the path values.
func (h *Handler) updateTarget(w http.ResponseWriter, r *http.Request) (stack.Ref, stack.UpdateID, bool) {
	ref, ok := h.updateRef(w, r)
	if !ok {
		var zero stack.Ref

		return zero, "", false
	}

	id, err := stack.ParseUpdateID(r.PathValue("update"))
	if err != nil {
		h.writeError(r.Context(), w, err)

		var zero stack.Ref

		return zero, "", false
	}

	return ref, id, true
}

// leaseToken reads the update lease token from the Authorization header. A
// missing or malformed token answers 401 without touching any store.
func (h *Handler) leaseToken(w http.ResponseWriter, r *http.Request) (token.Token, bool) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), updateTokenScheme)
	if !ok || raw == "" {
		h.writeError(r.Context(), w, identity.ErrUnauthenticated)

		return token.Token{}, false
	}

	tok, err := token.Parse(raw)
	if err != nil {
		h.writeError(r.Context(), w, err)

		return token.Token{}, false
	}

	return tok, true
}

// readBody reads at most maxBodyBytes request bytes. An oversized body answers
// 413, an unreadable one 400.
func (h *Handler) readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	limit := int64(maxBodyBytes)

	body, err := io.ReadAll(io.LimitReader(http.MaxBytesReader(w, r.Body, limit), limit+1))
	if err != nil {
		if tooLarge, ok := errors.AsType[*http.MaxBytesError](err); ok && tooLarge != nil {
			h.writeTooLarge(w, r, limit)
		} else {
			h.writeInvalidBody(r.Context(), w)
		}

		return nil, false
	}

	if int64(len(body)) > limit {
		h.writeTooLarge(w, r, limit)

		return nil, false
	}

	return body, true
}

// writeTooLarge answers a request body over the route's size limit.
func (h *Handler) writeTooLarge(w http.ResponseWriter, r *http.Request, limit int64) {
	h.writeError(r.Context(), w, fmt.Errorf("%w: body over %d bytes", stack.ErrTooLarge, limit))
}

// decodeEvents reads the group of engine events that the CLI posts during an
// update. Each event stays opaque: only its sequence and timestamp are read,
// the rest is stored as sent. A body with no "events" has no event.
func decodeEvents(d *bodyDecoder) ([]stack.Event, error) {
	var raws []json.RawMessage

	_, err := d.field("events", func() error {
		var err error

		raws, err = readList[json.RawMessage](d, maxEventsPerBatch)

		return err
	})
	if err != nil {
		return nil, err
	}

	events := make([]stack.Event, 0, len(raws))

	for _, raw := range raws {
		event, err := parseEvent(raw)
		if err != nil {
			return nil, err
		}

		events = append(events, event)
	}

	return events, nil
}

// parseEvent reads one engine event's sequence and timestamp and keeps its
// JSON as the opaque payload.
func parseEvent(raw json.RawMessage) (stack.Event, error) {
	var header struct {
		Timestamp int64 `json:"timestamp"`
		Sequence  int   `json:"sequence"`
	}

	if err := json.Unmarshal(raw, &header); err != nil {
		return stack.Event{}, fmt.Errorf("%w: %w", errInvalidBody, err)
	}

	return stack.Event{
		Timestamp: time.Unix(header.Timestamp, 0).UTC(),
		Payload:   []byte(raw),
		Sequence:  int64(header.Sequence),
	}, nil
}

// writeInvalidBody answers a request body that is not valid JSON.
func (h *Handler) writeInvalidBody(ctx context.Context, w http.ResponseWriter) {
	h.writeFailure(ctx, w, coded(http.StatusBadRequest, invalidBodyMessage, errcode.RequestBodyInvalid))
}
