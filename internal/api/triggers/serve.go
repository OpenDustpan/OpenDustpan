package triggers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"opendustpan.org/opendustpan/internal/api/admit"
	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/cron"
	"opendustpan.org/opendustpan/internal/driftsvc"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/manualtarget"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// maxBody bounds the body of a request. The longest body that
// is valid has trigger.MaxPaths patterns of trigger.MaxPathPatternBytes bytes,
// about 16.5 KiB.
const maxBody = 32 << 10

type unitResponse struct {
	ID   string `json:"id"`
	Tool string `json:"tool"`
	Name string `json:"name"`
}

// frequencyBody is the frequency of a schedule trigger, in a request and in an
// answer. Exactly one of the two fields is set.
type frequencyBody struct {
	Preset cron.Preset `json:"preset,omitempty"`
	Cron   string      `json:"cron,omitempty"`
}

// frequencyAnswer is the frequency of a schedule trigger in an answer. The
// request has no expression: a client cannot set the minute and the hour of a
// preset. Expression is the five-field cron expression, in UTC, that the
// frequency means for the unit of the trigger. For a preset, it holds the
// offset that the unit ID sets.
type frequencyAnswer struct {
	Preset     cron.Preset `json:"preset,omitempty"`
	Cron       string      `json:"cron,omitempty"`
	Expression string      `json:"expression"`
}

// sourceBody names the source unit of a follows trigger in a request, by its
// unit ID.
type sourceBody struct {
	ID string `json:"id"`
}

// selection distinguishes an omitted manual-only binding from a null,
// empty or repeated selection. The manager checks the ID and authority.
type selection string

func (id *selection) UnmarshalJSON(data []byte) error {
	var value string
	if *id != "" || json.Unmarshal(data, &value) != nil || value == "" {
		return trigger.ErrRunAs
	}
	*id = selection(value)
	return nil
}

// saveBody is the body of the requests that create and replace a trigger. The
// server fixes the unit, from the path, and the last saver, from the caller. A
// client never sends them, and a field that is not in this type fails the
// request.
type saveBody struct {
	RunAsID   selection      `json:"runAsPrincipal,omitempty"`
	Kind      trigger.Kind   `json:"kind"`
	Frequency *frequencyBody `json:"frequency"`
	Source    *sourceBody    `json:"source"`
	// Paths is the filter of a review-request-push trigger. A body with no
	// paths, and an empty list, save a trigger with no filter of its own.
	Paths   []string `json:"paths,omitempty"`
	Enabled *bool    `json:"enabled"`
}

// triggerResponse is the answered document of a trigger.
type triggerResponse struct {
	RunAsID   string           `json:"runAsPrincipal,omitempty"`
	ID        string           `json:"id"`
	Namespace string           `json:"namespace"`
	Unit      unitResponse     `json:"unit"`
	Kind      trigger.Kind     `json:"kind"`
	Frequency *frequencyAnswer `json:"frequency,omitempty"`
	Source    *unitResponse    `json:"source,omitempty"`
	// Paths are the paths that a review-request-push trigger watches, also when
	// the trigger sets none. PathsOrigin is the level that gave them. A trigger
	// of another kind has neither.
	Paths       []string            `json:"paths,omitempty"`
	PathsOrigin unitsettings.Origin `json:"pathsOrigin,omitempty"`
	Enabled     bool                `json:"enabled"`
	// LastSaver is the subject of the person who saved the trigger last.
	LastSaver string `json:"lastSaver"`
	// NeedsNewSave is true when the last saver no longer holds the actions
	// that a start needs. The trigger then starts nothing until a person with
	// the actions saves it again.
	NeedsNewSave bool `json:"needsNewSave"`
}

// triggerDetail adds the fields that only a read of one trigger can return.
type triggerDetail struct {
	triggerResponse

	DeliveryHidden bool `json:"deliveryHidden,omitempty"`
}

type listResponse struct {
	Triggers []triggerResponse `json:"triggers"`
}

// fireBody is the optional body of the request that fires a trigger. The
// location is where the program and the config are in git. Until the settings
// of a unit hold a code location, a fire names one.
type fireBody struct {
	Reason   string           `json:"reason"`
	Location *locationRequest `json:"location"`
}

type locationRequest struct {
	Connection string `json:"connection"`
	Repository string `json:"repository"`
	Ref        string `json:"ref"`
	Directory  string `json:"directory"`
	Revision   string `json:"revision"`
}

type jobRef struct {
	ID string `json:"id"`
}

type fireResponse struct {
	Job jobRef `json:"job"`
}

// listTriggers answers GET .../units/{unit_id}/triggers with the triggers of the
// unit. The route wrapper allowed namespace:read and unit:read.
func (h *Handler) listTriggers(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	list, err := h.manager.List(ctx, p, t.ns.Name, t.unit.UnitID)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	out := listResponse{Triggers: make([]triggerResponse, 0, len(list))}
	for i := range list {
		one, err := h.toResponse(r, p, &list[i], t)
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		out.Triggers = append(out.Triggers, one.triggerResponse)
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

// getTrigger answers GET .../triggers/{trigger_id} with the trigger.
func (h *Handler) getTrigger(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	got, _, err := h.manager.Get(ctx, p, t.ns.Name, t.trigger.ID)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	out, err := h.toResponse(r, p, &got, t)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

func (h *Handler) refuseSchedulePool(
	w http.ResponseWriter,
	r *http.Request,
	p identity.Principal,
	obj identity.Object,
) {
	h.guard.Record(
		r.Context(),
		r,
		p,
		refusal.Denial{
			Action:       trigger.SettingsAction,
			Object:       obj,
			Reason:       "runner.pool-required",
			ReasonWithin: nil,
			Window:       0,
		},
	)
	problem.Writer{Logger: h.logger, KeepDenied: keepDenied, Classify: classify}.WriteProblem(r.Context(), w,
		problem.New(http.StatusConflict, errcode.RunnerPoolRequired, problem.JobPoolRequired,
			errcode.Identifier("purpose", "jobs"), errcode.Identifier("feature", "schedule-triggers")))
}

func missingSchedulePool(kind trigger.Kind, err error) bool {
	return kind == trigger.KindSchedule && errors.Is(err, runner.ErrPoolRequired) && !errors.Is(err, identity.ErrDenied)
}

// createTrigger answers POST .../units/{unit_id}/triggers with the trigger that
// the request saves. The caller becomes its last saver.
func (h *Handler) createTrigger(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	in, err := h.saveInput(w, r, t)
	if err != nil {
		h.recordSaveRefusal(r, p, t.obj, err)
		h.writeError(ctx, w, err)

		return
	}

	if !h.refuseOverLimit(w, r, p, t, limitSave{in: &in, old: nil}) {
		return
	}

	if err = h.readBeforeSave(ctx, &in, t); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	got, err := h.manager.Create(ctx, p, requestInfo(r), in)
	if err != nil {
		if missingSchedulePool(in.Kind, err) {
			h.refuseSchedulePool(w, r, p, t.obj)
			return
		}
		h.manageError(r, p, err)
		h.recordSaveRefusal(r, p, t.obj, err)
		h.writeError(ctx, w, err)

		return
	}

	out, err := h.toResponse(r, p, &got, t)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("Location", triggerLocation(t, got.ID))
	h.writeJSON(ctx, w, http.StatusCreated, out.triggerResponse)
}

// replaceTrigger answers PUT .../triggers/{trigger_id} with the trigger that the
// request saves in place of the old one. The caller becomes its last saver.
func (h *Handler) replaceTrigger(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	in, err := h.saveInput(w, r, t)
	if err != nil {
		h.recordSaveRefusal(r, p, t.obj, err)
		h.writeError(ctx, w, err)

		return
	}

	old := t.trigger
	if !h.refuseOverLimit(w, r, p, t, limitSave{in: &in, old: &old}) {
		return
	}

	if err = h.readBeforeSave(ctx, &in, t); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	got, err := h.manager.Replace(ctx, p, requestInfo(r), t.trigger.ID, in)
	if err != nil {
		if missingSchedulePool(in.Kind, err) {
			h.refuseSchedulePool(w, r, p, t.obj)
			return
		}
		h.manageError(r, p, err)
		h.recordSaveRefusal(r, p, t.obj, err)
		h.writeError(ctx, w, err)

		return
	}

	out, err := h.toResponse(r, p, &got, t)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, out.triggerResponse)
}

// deleteTrigger answers DELETE .../triggers/{trigger_id} with 204.
func (h *Handler) deleteTrigger(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	if err := h.manager.Delete(ctx, p, requestInfo(r), t.ns.Name, t.trigger.ID); err != nil {
		h.manageError(r, p, err)
		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// fireTrigger answers POST .../triggers/{trigger_id}/fire with the job that
// the fire starts. The job service checks the start action of the caller and
// applies the gates, the approval rules, the freezes and the manual locks. With
// an Idempotency-Key header, two fires of one caller with one key give the same
// job. Without one, a double click of one person within one minute gives the
// same job, and a double click across a minute boundary can give two.
func (h *Handler) fireTrigger(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	// Authorize the path unit before looking up a trigger on it.
	if err := h.readTrigger(r, t, h.store.Get); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// Defense in depth: the store looks a trigger up by its ID, readTrigger
	// checks the namespace and the unit, and the manager and the dispatcher check
	// the row that they read. This check does not rely on them.
	row := &t.trigger
	if row.ID != trigger.ID(r.PathValue("trigger_id")) || row.Unit.Tool != t.unit.Tool {
		h.writeError(ctx, w, errNotFound)

		return
	}

	key, err := idempotencyKey(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	in, err := readFireInput(w, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if err = h.guard.CheckRepository(r, p, identity.ActionUnitRunPlan, t.obj, in.Location.Repository); err != nil {
		h.writeError(ctx, w, fmt.Errorf("%w: %w", trigger.ErrInvalid, err))

		return
	}

	// A fire starts a job, which inserts a durable operation that only a
	// worker runs.
	if err = admit.Start(ctx, h.workers); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	in.IdempotencyKey = key
	in.Request = requestInfo(r)

	ctx = manualtarget.With(ctx, row.Unit, string(row.Kind))
	id, err := h.manager.Fire(ctx, p, t.ns.Name, row.ID, in)
	if err != nil {
		h.recordFireRefusal(r, p, t.obj, err)
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("Location", "/api/dustpan/v1/namespaces/"+url.PathEscape(t.ns.Name.String())+"/jobs/"+
		url.PathEscape(string(id)))
	h.writeJSON(ctx, w, http.StatusCreated, fireResponse{Job: jobRef{ID: string(id)}})
}

// idempotencyKey returns the key of the request, or "" for a request with no
// key. A key that is not valid, or a second key, is an error.
func idempotencyKey(r *http.Request) (string, error) {
	values := apidesc.HeaderValues(r, idempotencyHeader)

	switch len(values) {
	case 0:
		return "", nil
	case 1:
		k, err := idempotency.ParseKey(values[0])
		if err != nil {
			return "", fmt.Errorf("%w: send 1 to %d printable ASCII characters", err, idempotency.MaxKeyLength)
		}

		// Defense in depth: the job service refuses the prefix too. A key
		// with the prefix of the drift checks of the server could name the
		// job of a drift check of the same caller, so no fire sends one.
		if driftsvc.ReservedKey(string(k)) {
			return "", fmt.Errorf(
				"%w: a key does not start with %q",
				idempotency.ErrInvalidKey,
				driftsvc.CheckKeyPrefix,
			)
		}

		return string(k), nil
	default:
		return "", fmt.Errorf("%w: send one Idempotency-Key header", idempotency.ErrInvalidKey)
	}
}

// recordFireRefusal writes the audit entry of a fire that the server refused.
// The manager names the action that it refused, and RecordStart writes the
// entry of a refusal of the job service.
func (h *Handler) recordFireRefusal(r *http.Request, p identity.Principal, obj identity.Object, err error) {
	if _, ok := errors.AsType[*trigger.DeniedError](err); ok {
		h.manageError(r, p, err)
		return
	}

	// The dispatcher wrote the entry of these refusals.
	if errors.Is(err, trigger.ErrSaverDenied) || errors.Is(err, trigger.ErrRunAs) {
		return
	}

	if denial, ok := refusal.Start(err, identity.ActionUnitRunPlan, obj, ""); ok {
		h.guard.RecordStart(r, p, denial)
	}
}

// savedAuthorReason returns the reason of the entry of a save that the
// classification of the author refuses, and empty for another error. A
// classification that cannot be read is a fault: the caller gets the answer of a
// fault, and the entry says that the server saved nothing.
func savedAuthorReason(err error) string {
	switch {
	case errors.Is(err, trigger.ErrSaverClassified):
		return errcode.TriggerSaverDenied
	case errors.Is(err, trigger.ErrSaverUnread):
		return "the classification of the author cannot be read"
	default:
		return ""
	}
}

// recordSaveRefusal records the refusal of an author who has a classification or
// whose classification cannot be read, and a binding, pool or limit refusal. Only a limit
// refusal includes the effective value. A binding refusal never names
// the selected principal.
func (h *Handler) recordSaveRefusal(r *http.Request, p identity.Principal, obj identity.Object, err error) {
	if errors.Is(err, trigger.ErrRunAs) {
		h.guard.Record(
			r.Context(),
			r,
			p,
			refusal.Denial{
				Action:       trigger.SettingsAction,
				Object:       obj,
				Reason:       "trigger.run-as-denied",
				ReasonWithin: nil,
				Window:       0,
			},
		)
		return
	}
	if reason := savedAuthorReason(err); reason != "" {
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: trigger.SettingsAction, Object: obj, Reason: reason,
			ReasonWithin: nil, Window: 0,
		})
		return
	}
	if errors.Is(err, runner.ErrPoolRequired) && !errors.Is(err, identity.ErrDenied) {
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action:       trigger.SettingsAction,
			Object:       obj,
			Reason:       errcode.RunnerPoolRequired,
			ReasonWithin: nil,
			Window:       0,
		})
		return
	}
	limitErr, ok := errors.AsType[*trigger.LimitError](err)
	if !ok {
		return
	}

	reason := fmt.Sprintf("trigger limit of the unit is %d", limitErr.Limit)
	if limitErr.Followers {
		reason = fmt.Sprintf("follower limit of the source is %d", limitErr.Limit)
	}

	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action: trigger.SettingsAction, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0,
	})
}

// manageError writes the audit entry of a refusal of an action that the manager
// checked and the wrapper did not: for example unit:read on the source unit of a
// follows trigger. The wrapper writes the entry of its own refusals.
func (h *Handler) manageError(r *http.Request, p identity.Principal, err error) {
	var denied *trigger.DeniedError
	if !errors.As(err, &denied) {
		return
	}

	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action: denied.Action, Object: denied.Object, Reason: refusal.ReasonPolicy, ReasonWithin: nil, Window: 0,
	})
}

// requestInfo describes the request for the audit entry of a change.
func requestInfo(r *http.Request) trigger.RequestInfo {
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))

	return trigger.RequestInfo{
		Channel:   facts.Channel(),
		SourceIP:  facts.SourceIP(),
		UserAgent: facts.UserAgent(),
		RequestID: facts.RequestID(),
	}
}

// triggerLocation returns the path of the trigger id on the unit of t.
func triggerLocation(t *target, id trigger.ID) string {
	return "/api/dustpan/v1/namespaces/" + url.PathEscape(t.ns.Name.String()) + "/units/" +
		url.PathEscape(t.unit.UnitID) + "/triggers/" + url.PathEscape(string(id))
}

// readRaw reads the body of the request. It refuses a body above maxBody bytes.
func readRaw(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("%w: send at most %d bytes of JSON", errBody, maxBody)
	}

	return raw, nil
}

// decodeBody decodes one JSON object into v. It refuses an unknown field and
// data after the document.
func decodeBody(raw []byte, v any) error {
	// The decoder replaces a bad byte and a lone surrogate escape with U+FFFD,
	// so a check of the decoded text cannot see them.
	if textbody.Refused(raw) {
		return fmt.Errorf("%w: send valid UTF-8 text", errBody)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	if err := dec.Decode(v); err != nil {
		if errors.Is(err, trigger.ErrRunAs) {
			return trigger.ErrRunAs
		}
		return fmt.Errorf("%w: send one JSON object with a known field set", errBody)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: send one JSON object only", errBody)
	}

	return nil
}

// readFireInput reads the optional body of a fire. An empty body is no reason
// and no location.
func readFireInput(w http.ResponseWriter, r *http.Request) (trigger.FireInput, error) {
	none := trigger.FireInput{Reason: "", IdempotencyKey: "", Request: requestInfo(r), Location: job.Location{
		Connection: "", Repository: "", Ref: "", Directory: "", Revision: "",
	}}

	raw, err := readRaw(w, r)
	if err != nil {
		return none, err
	}

	if len(bytes.TrimSpace(raw)) == 0 {
		return none, nil
	}

	var body fireBody
	if err := decodeBody(raw, &body); err != nil {
		return none, err
	}

	in := trigger.FireInput{Reason: body.Reason, Location: none.Location, IdempotencyKey: "", Request: none.Request}
	if l := body.Location; l != nil {
		in.Location = job.Location{
			Connection: l.Connection, Repository: l.Repository, Ref: l.Ref, Directory: l.Directory,
			Revision: l.Revision,
		}
	}

	return in, nil
}

// saveInput builds the input of the manager from the body. It checks each field
// against an allowlist and refuses a value without changing it.
func (h *Handler) saveInput(w http.ResponseWriter, r *http.Request, t *target) (trigger.SaveInput, error) {
	raw, err := readRaw(w, r)
	if err != nil {
		return trigger.SaveInput{}, err
	}

	var body saveBody
	err = decodeBody(raw, &body)
	if err != nil {
		return trigger.SaveInput{}, err
	}

	kind := body.Kind
	if !kind.Valid() {
		return trigger.SaveInput{}, fmt.Errorf("%w: the kind is one of review-request-push, schedule and follows",
			trigger.ErrInvalid)
	}

	in := trigger.SaveInput{
		RunAsID:   string(body.RunAsID),
		Namespace: t.ns.Name, UnitID: t.unit.UnitID, Kind: kind, Frequency: trigger.Frequency{Preset: "", Cron: ""},
		SourceID: "", Paths: trigger.StoredPaths(""), Enabled: true,
	}

	in.Paths, err = trigger.NewPaths(body.Paths)
	if err != nil {
		return trigger.SaveInput{}, err
	}

	if body.Enabled != nil {
		in.Enabled = *body.Enabled
	}

	if f := body.Frequency; f != nil {
		in.Frequency = trigger.Frequency{Preset: f.Preset, Cron: f.Cron}
	}

	if s := body.Source; s != nil {
		if s.ID == "" {
			return trigger.SaveInput{}, fmt.Errorf("%w: name the source unit by its unit ID", trigger.ErrInvalid)
		}

		in.SourceID = s.ID
	}

	return in, nil
}

// toResponse maps a trigger to its wire shape for the caller p. t is the target
// of the request: its unit is the unit of the trigger. It returns
// errBrokenFrequency when the stored frequency of a schedule trigger has no
// expression. The caller answers it as a failure of the server.
func (h *Handler) toResponse(
	r *http.Request, p identity.Principal, got *trigger.Trigger, t *target,
) (triggerDetail, error) {
	out := triggerResponse{
		RunAsID:      "",
		ID:           string(got.ID),
		Namespace:    got.Unit.Namespace.String(),
		Unit:         unitResponse{ID: t.unit.UnitID, Tool: toolLabel(t.unit.Tool), Name: t.unit.Name},
		Kind:         got.Kind,
		Frequency:    nil,
		Source:       nil,
		Paths:        nil,
		PathsOrigin:  "",
		Enabled:      got.Enabled,
		LastSaver:    got.LastSaver,
		NeedsNewSave: !h.manager.SaverOK(r.Context(), got),
	}

	if got.Kind == trigger.KindSchedule {
		expr, err := got.Frequency.Expression(got.Unit)
		if err != nil {
			faultlog.LogFault(r.Context(), h.logger, "stored frequency has no expression",
				faultlog.Cause(err), "trigger.frequency")

			return triggerDetail{}, errBrokenFrequency
		}

		out.Frequency = &frequencyAnswer{Preset: got.Frequency.Preset, Cron: got.Frequency.Cron, Expression: expr}
	}

	if got.Kind == trigger.KindReviewRequestPush {
		var settings *unitsettings.Settings

		// A trigger with its own paths does not use the settings, so a failed
		// read of them cannot fail its answer.
		if got.Paths.IsZero() {
			var err error

			settings, err = h.unitSettings(r.Context(), t)
			if err != nil {
				return triggerDetail{}, err
			}
		}

		out.Paths, out.PathsOrigin = trigger.EffectivePaths(got, settings)
	}

	if (got.Kind == trigger.KindFollows || got.Kind == trigger.KindSchedule) &&
		got.RunAsID != "" && h.manager.ShowsBinding(r.Context(), p, got.RunAsID) {
		out.RunAsID = got.RunAsID
	}

	detail := triggerDetail{triggerResponse: out, DeliveryHidden: false}
	if got.Kind == trigger.KindFollows {
		detail.Source, detail.DeliveryHidden = h.sourceResponse(r, p, got.Source)
	}

	return detail, nil
}

// unitSettings returns the settings record of the unit of t, or nil for a unit
// with no record and for a server that keeps no unit settings. It reads the
// record once for each request. The route wrapper allowed unit:read on the unit,
// which is the action that a read of the record needs.
func (h *Handler) unitSettings(ctx context.Context, t *target) (*unitsettings.Settings, error) {
	if h.settings == nil || t.settingsRead {
		return t.settings, nil
	}

	got, err := h.settings.Get(ctx, t.obj)

	switch {
	case errors.Is(err, unitsettings.ErrNotFound):
		t.settings = nil
	case err != nil:
		return nil, fmt.Errorf("read the settings of the unit: %w", err)
	default:
		t.settings = &got
	}

	t.settingsRead = true

	return t.settings, nil
}

// readBeforeSave reads the unit settings that the answer to a save of in
// needs, so that a failed read refuses the save and does not fail the answer to
// a trigger that the server saved.
func (h *Handler) readBeforeSave(ctx context.Context, in *trigger.SaveInput, t *target) error {
	if in.Kind != trigger.KindReviewRequestPush || !in.Paths.IsZero() {
		return nil
	}

	_, err := h.unitSettings(ctx, t)

	return err
}

// sourceResponse describes the source unit of a follows trigger. A source that
// the inventory no longer knows, and a source that p cannot read, have their ID
// and tool only. The boolean is true when the server could not confirm that p can
// read the source: p has no access, the source is gone, or the check failed. The
// answer is the same for each cause. The log has the class of a failed check.
func (h *Handler) sourceResponse(r *http.Request, p identity.Principal, source graph.Unit) (*unitResponse, bool) {
	out := &unitResponse{ID: source.ID, Tool: toolLabel(source.Tool), Name: ""}

	ok, err := h.manager.ShowsUnit(r.Context(), p, source)
	if err != nil {
		faultlog.LogFault(r.Context(), h.logger, "cannot check the read of the source of a trigger",
			faultlog.Cause(err), "trigger.source-read")
	}

	if !ok {
		return out, true
	}

	e, err := h.units.GetUnit(r.Context(), source.ID)
	if err == nil && e.Namespace == source.Namespace && e.UnitID == source.ID && e.Tool == source.Tool {
		out.Name = e.Name
	}

	return out, false
}

// cycleUnits describes the units of a loop in order, for the answer of a
// refused save. It answers only the units that the manager marked readable for
// the caller.
//
// Defense in depth: the manager gives no name to a unit that the caller cannot
// read. This check stays so that a cycle error that did not pass the manager
// names no unit, and it does not rely on the manager.
func cycleUnits(cycle *trigger.CycleError) []problem.Unit {
	out := make([]problem.Unit, 0, len(cycle.Path))

	for _, u := range cycle.Path {
		if !cycle.Readable[u] {
			continue
		}

		out = append(out, problem.Unit{ID: u.ID, Tool: toolLabel(u.Tool), Name: cycle.Names[u]})
	}

	return out
}

// cycleMessage is the message of the answer of a refused save that closes a
// loop. A cycle error with no readable marks names no unit.
//
// Defense in depth: the manager marks the units that the caller may read. This
// check stays so that a cycle error that did not pass the manager names no
// unit, and it does not rely on the manager.
func cycleMessage(cycle *trigger.CycleError) string {
	if cycle.Readable == nil {
		return trigger.ErrCycle.Error()
	}

	return refusal.Clean(cycle.Error(), problem.MaxMessageBytes)
}

// toolLabel maps a stored lowercase tool code to the tool label of the
// glossary ("Pulumi" or "OpenTofu"). A code without a label answers unchanged,
// so that a new tool still reads.
func toolLabel(code string) string {
	switch code {
	case "pulumi":
		return "Pulumi"
	case "opentofu":
		return "OpenTofu"
	default:
		return code
	}
}
