package jobs

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// DecisionRecords reads the decision records of a namespace. gate.Records meets
// it.
type DecisionRecords interface {
	// Get returns the record id of ns. It returns gate.ErrNotFound for an
	// unknown ID and for a record of another namespace.
	Get(ctx context.Context, ns namespace.Name, id gate.RecordID) (gate.Record, error)
}

// decisionResponse names the decision record of a stored plan and its result:
// allow, warn, awaiting-approval, deny or error.
type decisionResponse struct {
	Record string    `json:"record"`
	Result string    `json:"result"`
	At     time.Time `json:"at"`
	// NextEvaluationAt is the first time at which the server asks the gates
	// again. Only the result error has it.
	NextEvaluationAt *time.Time `json:"nextEvaluationAt,omitempty"`
	// StartAction is the action on the unit that a person needs to start the apply
	// after a warn. The answer has it while the job waits for that start.
	StartAction string `json:"startAction,omitempty"`
	// Start is the start of the apply by a person after a warn.
	Start *applyStartResponse `json:"start,omitempty"`
	// Gates names each gate in enforce mode that matched or failed. Only a caller who may read
	// the gates of the namespace gets it, and Cause. An empty list says that no gate matched or
	// failed. The answer has no list when the caller may not read the gates, and when the
	// server cannot read the decision record.
	Gates []decisionGateResponse `json:"gates,omitzero"`
	// Unchecked names each gate in enforce mode that did not match and could not check facts,
	// because the server does not know them. The same callers get it.
	Unchecked []uncheckedGateResponse `json:"unchecked,omitempty"`
	// Cause says why no gate decided, for example because a fact has no source.
	Cause string `json:"cause,omitempty"`
}

// applyStartResponse is the start of an apply by a person after a warn.
type applyStartResponse struct {
	Subject     string    `json:"subject"`
	PrincipalID string    `json:"principalID,omitempty"`
	At          time.Time `json:"at"`
}

// decisionGateResponse is one gate that matched or failed.
type decisionGateResponse struct {
	// ID is the ID of the gate in its scope, and the name that people see.
	ID string `json:"id"`
	// Policy names the gate in the whole installation: its scope and its ID.
	Policy  string `json:"policy"`
	Version int64  `json:"version"`
	Outcome string `json:"outcome"`
	// Failed is true for a gate that the engine could not evaluate.
	Failed  bool   `json:"failed"`
	Message string `json:"message,omitempty"`
}

// uncheckedGateResponse is one gate that could not check facts of the change.
type uncheckedGateResponse struct {
	ID      string `json:"id"`
	Policy  string `json:"policy"`
	Version int64  `json:"version"`
	// Note says which facts the server does not know.
	Note string `json:"note"`
}

// decisionOf returns the answer for d, or nil for a phase with no valid decision.
func decisionOf(d *job.PlanDecision) *decisionResponse {
	// Defense in depth: the store validates a decision before it keeps it. This
	// check stays so that a restored row cannot put text into the answer. Such a
	// decision decides nothing. The check does not rely on the store.
	if d.Validate() != nil {
		return nil
	}

	out := &decisionResponse{
		Record: string(
			d.Record,
		),
		Result:           string(d.Result),
		At:               d.At,
		NextEvaluationAt: nil,
		StartAction:      "",
		Start:            nil,
		Gates:            nil,
		Unchecked:        nil,
		Cause:            "",
	}
	if next, again := d.NextEvaluation(); again {
		out.NextEvaluationAt = &next
	}

	if s := d.Start; s != nil {
		out.Start = &applyStartResponse{Subject: s.Subject, PrincipalID: s.PrincipalID, At: s.At}
	}

	return out
}

// fillStartAction names the action that starts the apply of j, when j waits for a
// person after a warn.
func fillStartAction(j *job.Job, out *jobResponse) {
	if j.Current < 0 || j.Current >= len(j.Phases) || out.Phases[j.Current].Decision == nil ||
		job.QueuedPlanStart(j, j.Phases[j.Current].Decision.Record) != nil {
		return
	}

	action, err := job.ConfirmAction(j)
	if err == nil {
		out.Phases[j.Current].Decision.StartAction = string(action)
	}
}

// fillDecisions adds the gates behind each plan decision of j to out, when p may
// read the gates of the namespace. The answer never fails for them: the job
// document stays complete without them, and it has the ID of the record.
func (h *Handler) fillDecisions(ctx context.Context, p identity.Principal, j *job.Job, out *jobResponse) {
	if h.decisions == nil {
		return
	}

	ns := j.Spec.Unit.Namespace()
	checked := false

	for i := range j.Phases {
		if j.Phases[i].Decision == nil || i >= len(out.Phases) || out.Phases[i].Decision == nil {
			continue
		}

		// The same action as the route of the decision record. A refusal writes no
		// entry, because the caller asked for the job and gets it.
		if !checked &&
			h.authz.Authorize(ctx, p, identity.ActionNamespaceReadGates, identity.NamespaceObject(ns)) != nil {
			return
		}

		checked = true

		if rec, ok := h.decisionRecord(ctx, j, j.Phases[i].Decision.Record); ok {
			fillDecision(out.Phases[i].Decision, &rec)
		}
	}
}

// decisionRecord returns the decision record id of j. It reports false when the
// record is gone, when the read fails, and when the record is not one of j.
func (h *Handler) decisionRecord(ctx context.Context, j *job.Job, id gate.RecordID) (gate.Record, bool) {
	var none gate.Record

	ns := j.Spec.Unit.Namespace()

	rec, err := h.decisions.Get(ctx, ns, id)
	// The retention removes a record before its job.
	if errors.Is(err, gate.ErrNotFound) {
		return none, false
	}

	if err != nil {
		h.logger.WarnContext(ctx, "the job answer names no gate of a plan decision",
			slog.String("job", string(j.ID)), slog.String("error", err.Error()))

		return none, false
	}

	// Defense in depth: the store selects the record by its namespace, and the
	// reconcile stored the ID. This check stays so that a damaged or restored
	// job never shows the gates of another change. It does not rely on either.
	if rec.Namespace != ns || rec.Change.Kind != gate.ChangeJob || rec.Change.ID != string(j.ID) {
		h.logger.WarnContext(ctx, "the decision record of a job names another change",
			slog.String("job", string(j.ID)))

		return none, false
	}

	return rec, true
}

// fillDecision adds each gate of rec in enforce mode that matched, failed or could
// not check facts, and the cause of rec.
func fillDecision(out *decisionResponse, rec *gate.Record) {
	out.Gates = []decisionGateResponse{}

	for i := range rec.Units {
		u := &rec.Units[i]
		if out.Cause == "" {
			out.Cause = string(u.Cause)
		}

		for k := range u.Gates {
			g := &u.Gates[k]
			if g.Mode == gate.ModeEnforce && g.Note != "" {
				out.Unchecked = append(out.Unchecked, uncheckedGateResponse{
					ID: string(g.Policy.ID), Policy: g.Policy.String(), Version: g.Version, Note: g.Note,
				})
			}

			// A gate in evaluate mode and a skipped error change no result.
			if g.Mode != gate.ModeEnforce || g.Skipped || (!g.Matched && !g.Error) {
				continue
			}

			out.Gates = append(out.Gates, decisionGateResponse{
				ID: string(g.Policy.ID), Policy: g.Policy.String(), Version: g.Version,
				Outcome: string(g.Outcome), Failed: g.Error, Message: g.Message,
			})
		}
	}
}
