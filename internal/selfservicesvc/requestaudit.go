package selfservicesvc

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// requestCall is one call of the request service: who calls, and the actions
// that the call needs. The first action is the one of its audit entry.
type requestCall struct {
	svc          *Requests
	actor        *job.Actor
	ns           namespace.Name
	requirements []selfservice.Requirement
	changes      []audit.Change
	breakGlass   *job.BreakGlass
	reason       string
	channel      audit.Channel
	read         bool
}

// call returns the call of the submit. Its requirements are empty when
// selfservice.Requirements refuses the target, and authorize then denies. Until
// the operation is known, the object is the blueprint of the document.
func (w *submit) call() *requestCall {
	op := w.op
	if op == "" {
		op = selfservice.OperationCreate
	}

	target := selfservice.Target{
		Unit: w.stored.Unit, Namespace: w.doc.Namespace, Blueprint: w.doc.Blueprint.Name, Operation: op,
		BreakGlass: w.req.BreakGlass != nil,
	}

	requirements, err := selfservice.Requirements(selfservice.OpSubmit, target)
	if err != nil {
		requirements = nil
	}

	return &requestCall{
		svc: w.svc, actor: w.actor, ns: w.doc.Namespace, requirements: requirements, changes: w.changes(),
		breakGlass: w.req.BreakGlass, reason: w.req.Reason, channel: w.req.Channel, read: false,
	}
}

// readCall returns a read of the requests of ns, on the object of the namespace
// until the read finds its request.
func (s *Requests) readCall(a *job.Actor, ns namespace.Name) (*requestCall, error) {
	// Defense in depth: the route checks the namespace too. This check stays so
	// that an empty namespace never selects the requests of each namespace.
	if _, err := namespace.ParseName(ns.String()); err != nil {
		return nil, fmt.Errorf("%w: namespace of the self-service requests: %w", selfservice.ErrInvalid, err)
	}

	return &requestCall{
		svc: s, actor: a, ns: ns, changes: nil, breakGlass: nil, reason: "", channel: "", read: true,
		requirements: []selfservice.Requirement{{
			Action: selfservice.ActionSelfServiceRead,
			Object: selfservice.Object{
				Unit: identity.Object{}, Kind: selfservice.ObjectNamespace, Namespace: ns, Blueprint: "",
			},
		}},
	}, nil
}

// authorize checks each action of the call.
func (c *requestCall) authorize(ctx context.Context) error {
	// Defense in depth: each call has an action. This check stays so that a call
	// with none is a denial and never passes.
	if len(c.requirements) == 0 {
		return fmt.Errorf("self-service request: %w", identity.ErrDenied)
	}

	for i := range c.requirements {
		r := &c.requirements[i]

		err := c.svc.cfg.Authorizer.Authorize(ctx, c.actor.Principal, r.Action, r.Object)
		if errors.Is(err, identity.ErrDenied) {
			// The text names no object, because a caller with no action must not
			// learn from it whether the request exists.
			return fmt.Errorf("self-service request: %w", identity.ErrDenied)
		}

		if err != nil {
			return fmt.Errorf("authorize self-service request: %w", err)
		}
	}

	return nil
}

// fail appends the audit entry of the error err and returns err. A denied read
// becomes selfservice.ErrNotFound. The entry holds no text of the error.
func (c *requestCall) fail(ctx context.Context, err error) error {
	auditErr := c.recordError(ctx, err)

	if c.read && errors.Is(err, identity.ErrDenied) {
		err = errRequestNotFound
	}

	if auditErr != nil {
		return errors.Join(err, auditErr)
	}

	return err
}

// recordError appends the audit entry of the error err.
func (c *requestCall) recordError(ctx context.Context, err error) error {
	outcome, reason := refusalOf(err)

	if auditErr := c.record(ctx, outcome, reason); auditErr != nil {
		return fmt.Errorf("audit self-service request failure: %w", auditErr)
	}

	return nil
}

// record appends the audit entry of a refused or failed call.
func (c *requestCall) record(ctx context.Context, outcome audit.Outcome, reason string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), failureAuditTimeout)
	defer cancel()

	entry, err := c.entry(ctx, outcome)
	// The reason of the entry says why the server refused the call. So the reason
	// of the caller is a change. With a break-glass, changes has the one of the
	// submit.
	key, given := "submit-reason", c.reason
	if c.breakGlass != nil {
		key, given = "break-glass-reason", c.breakGlass.Reason
	}

	if given != "" && audit.ValidateReason(given) == nil {
		entry.Changes = append(entry.Changes, textChange(key, given))
	}

	if err != nil {
		// The entry cannot hold the reference of the agent, and a refusal still
		// needs an entry.
		reason += "; the agent reference is not valid"
	}

	entry.Reason = reason

	fence, err := fenceOf(ctx, c.svc.cfg.Fences, c.ns)
	if errors.Is(err, namespace.ErrNotFound) {
		// A namespace that does not exist has no audit log. The caller gets the
		// answer of a namespace that exists, so the answer does not tell.
		return nil
	}

	if err != nil {
		return err
	}

	if _, err = c.svc.cfg.Audit.Append(ctx, fence, entry); err != nil {
		return fmt.Errorf("append the entry: %w", err)
	}

	return nil
}

// refusalOf returns the outcome and the reason of the audit entry of err. Each
// answer to a fault of the call is a denial. Each other error is a failure of the
// server.
func refusalOf(err error) (audit.Outcome, string) {
	if errors.Is(err, errCollectionGone) {
		return audit.OutcomeDenied, errCollectionGone.Error()
	}

	if check, ok := errors.AsType[*selfservice.CheckError](err); ok {
		return audit.OutcomeDenied, "failed checks: " + failureCodes(check.Failures)
	}

	if denied, ok := errors.AsType[*CollectionDeniedError](err); ok {
		if denied.missing {
			return audit.OutcomeDenied, errCollectionGone.Error()
		}

		return audit.OutcomeDenied, "the requester does not have " + string(denied.Action) +
			" on the collection of the blueprint"
	}

	for _, refusal := range []struct {
		err    error
		reason string
	}{
		{identity.ErrDenied, "the caller does not have the action"},
		{job.ErrAgentDenied, "an agent cannot ask for break-glass"},
		{job.ErrFrozen, "a change freeze is active"},
		{runner.ErrPoolRequired, errcode.RunnerPoolRequired},
		{selfservice.ErrInFlight, "another revision has not ended"},
		{selfservice.ErrNotFound, "the namespace has no such object"},
		{selfservice.ErrConflict, "the request changed during the submit"},
		{selfservice.ErrLimit, "the submit is above a limit"},
		{selfservice.ErrInvalid, "the submit is not valid"},
	} {
		if errors.Is(err, refusal.err) {
			return audit.OutcomeDenied, refusal.reason
		}
	}

	return audit.OutcomeFailure, "the server could not do the call"
}

// failureCodes returns the codes of failures with no duplicate, sorted. It has a
// bound, because the codes are a fixed list.
func failureCodes(failures []selfservice.Failure) string {
	codes := make([]string, 0, len(failures))
	for i := range failures {
		codes = append(codes, string(failures[i].Code))
	}

	slices.Sort(codes)

	return strings.Join(slices.Compact(codes), ", ")
}

// entry returns the audit entry of the call. The reason is the one of the
// submit, or the one of its break-glass. With an error, which is about the agent
// reference only, the entry has no agent block.
func (c *requestCall) entry(ctx context.Context, outcome audit.Outcome) (audit.Entry, error) {
	action, object, objectID := selfservice.ActionSelfServiceRequest, c.ns.String(), ""

	if len(c.requirements) > 0 {
		action = c.requirements[0].Action

		object = objectText(&c.requirements[0].Object)
		objectID = c.requirements[0].Object.Unit.UnitID()
	}

	kind, reason := audit.KindChange, c.reason

	switch {
	case c.read:
		kind = audit.KindReadAccess
	case c.breakGlass != nil:
		kind, reason = audit.KindOverride, c.breakGlass.Reason
	default:
	}

	channel := c.channel
	if channel == "" || !submitChannel(channel) {
		// checkSubmit refuses an unknown channel, and the refusal needs an entry.
		channel = audit.ChannelFrom(ctx)
	}

	origin, err := originOf(c.actor.Agent, channel, c.breakGlass != nil)

	p := &c.actor.Principal

	return audit.Entry{
		At:            c.svc.cfg.Clock.Now().UTC(),
		Namespace:     c.ns,
		Subject:       p.Subject,
		IDPSubject:    "",
		TokenID:       p.TokenID,
		Action:        string(action),
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       c.changes,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       channel,
		Kind:          kind,
		Outcome:       outcome,
		RequestID:     "",
		ObjectID:      objectID,
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: string(p.Kind),
		JobID:         p.JobID,
		Reason:        reason,
		Origin:        origin,
	}, err
}

// submitChannel reports whether a submit can state the channel c. Empty takes the
// channel of the context.
func submitChannel(c audit.Channel) bool {
	return slices.Contains([]audit.Channel{
		"", audit.ChannelAPI, audit.ChannelConsole, audit.ChannelAgent, audit.ChannelMCP, audit.ChannelMCPProxy,
	}, c)
}

// originOf returns the agent block of an entry, or nil for a person with no
// break-glass. An outside agent has a session only, as in the entry of a job
// start. It returns selfservice.ErrInvalid for a reference that an entry cannot
// hold.
func originOf(agent job.AgentRef, channel audit.Channel, breakGlass bool) (*audit.Origin, error) {
	session := string(agent)
	run := session

	if channel == audit.ChannelMCP || channel == audit.ChannelMCPProxy {
		run = ""
	}

	origin, err := audit.NewOrigin(audit.OriginArgs{
		Run: run, Session: session, Tool: "", ArgsDigest: "", BreakGlass: breakGlass, SecretStage: "",
		DelegationID: "",
	})
	if err != nil {
		return nil, fmt.Errorf("%w: agent of the call: %w", selfservice.ErrInvalid, err)
	}

	return origin, nil
}

func objectText(o *selfservice.Object) string {
	switch o.Kind {
	case selfservice.ObjectBlueprint:
		return selfservice.BlueprintRef{Namespace: o.Namespace, Name: o.Blueprint}.String()
	case selfservice.ObjectUnit:
		return o.Unit.String()
	case selfservice.ObjectNamespace, selfservice.ObjectCollection, selfservice.ObjectPrincipal:
		return o.Namespace.String()
	default:
		return fmt.Sprintf("%s/%q", o.Namespace, o.Kind)
	}
}

// changes says what the submit asks for, also when the server refuses it. The
// names passed the check of the document.
func (w *submit) changes() []audit.Change {
	out := []audit.Change{
		textChange("request", w.doc.Name),
		textChange("blueprint-version", strconv.Itoa(w.doc.Blueprint.Version)),
	}

	if w.op != "" {
		out = append(out, textChange("operation", string(w.op)))
	} else {
		out = append(out, textChange("ensure", string(cmp.Or(w.doc.Ensure, selfservice.EnsurePresent))))
	}

	if w.compared {
		out = append(out, w.changedInputs()...)
	}

	// The collection tells a person who can read the audit log which grant is
	// missing, also when the answer to the requester does not name it.
	if w.collection.id != "" {
		out = append(out, textChange("collection-id", w.collection.id))
	}

	if w.collection.name != "" {
		out = append(out, textChange("collection", w.collection.name.String()))
	}

	if w.stored.ID != "" {
		out = append(out, textChange("request-id", string(w.stored.ID)))
	}

	// The reason of the entry is the one of the break-glass.
	if w.req.BreakGlass != nil && w.req.Reason != "" && audit.ValidateReason(w.req.Reason) == nil {
		out = append(out, textChange("submit-reason", w.req.Reason))
	}

	return out
}

func textChange(key, value string) audit.Change {
	return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
}

// changedInputs returns one change with the sorted names of the inputs whose
// answer differs from the applied revision, also an answer that the document
// leaves out. It never holds an answer, because an answer can name an internal
// system. The revision holds the answers for its readers.
func (w *submit) changedInputs() []audit.Change {
	var before map[string]json.RawMessage
	if w.applied != nil {
		before = w.applied.Document.Inputs
	}

	var names []string

	for name, answer := range w.doc.Inputs {
		if old, ok := before[name]; !ok || !sameAnswer(old, answer) {
			names = append(names, name)
		}
	}

	for name := range before {
		if _, ok := w.doc.Inputs[name]; !ok {
			names = append(names, name)
		}
	}

	if len(names) == 0 {
		return nil
	}

	slices.Sort(names)

	return []audit.Change{textChange("changed-inputs", strings.Join(names, ", "))}
}

func sameAnswer(a, b json.RawMessage) bool {
	ca, errA := selfservice.CanonicalJSON(a)
	cb, errB := selfservice.CanonicalJSON(b)

	return errA == nil && errB == nil && bytes.Equal(ca, cb)
}
