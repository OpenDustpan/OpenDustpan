package inventory

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

const (
	namespaceRulesPath  = namespacePath + "/sharing-rules"
	collectionRulesPath = namespacePath + "/collections/{collection}/sharing-rules"
	unitRulesPath       = namespacePath + "/units/{unit_id}/sharing-rules"
	oneRuleSuffix       = "/{rule_id}"
)

// ruleCall is one call of a route for the rules of producer. The service is not nil.
type ruleCall struct {
	service  *outputsharesvc.RuleService
	caller   identity.Principal
	producer identity.Object
	// refuse writes the answer of an error. A route that takes the
	// Idempotency-Key header uses it, because the header needs the answer of the
	// error inside its call.
	refuse func(w http.ResponseWriter, r *http.Request, err error)
}

// serveRuleFunc serves one route for the rules of a producer.
type serveRuleFunc func(w http.ResponseWriter, r *http.Request, c *ruleCall) error

func (h *Handler) sharingRuleRoutes() []Route {
	var rows []Route
	add := func(path string, resolve ObjectResolver, read identity.Action) {
		for _, row := range []struct {
			method, suffix string
			action         identity.Action
			serve          serveRuleFunc
		}{
			{http.MethodGet, "", read, h.listRules},
			{http.MethodPost, "", identity.ActionUnitManageSharing, h.saveRule},
			{http.MethodGet, oneRuleSuffix, read, h.getRule},
			{http.MethodPut, oneRuleSuffix, identity.ActionUnitManageSharing, h.replaceRule},
			{http.MethodDelete, oneRuleSuffix, identity.ActionUnitManageSharing, h.removeRule},
		} {
			method, target, action, serve := row.method, path+row.suffix, row.action, row.serve
			rows = append(
				rows,
				Route{
					Method:           method,
					Path:             target,
					Scope:            route.ScopeAuthorized,
					Actions:          []identity.Action{action},
					Resolve:          resolve,
					NamespaceActions: nil,
					DeniedAsNotFound: false,
					Serve: func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
						d := refusal.Denial{Action: action, Object: obj, Reason: "", ReasonWithin: nil, Window: 0}
						refuse := func(w http.ResponseWriter, r *http.Request, err error) {
							h.writeRuleFailure(w, r, p, d, err)
						}
						c := ruleCall{service: nil, caller: p, producer: obj, refuse: refuse}
						if err := h.serveRule(w, r, c, serve); err != nil {
							refuse(w, r, err)
						}
					},
				},
			)
		}
	}
	add(namespaceRulesPath, resolveCollectionNamespace, identity.ActionNamespaceReadAccess)
	add(collectionRulesPath, resolveCollectionPath, identity.ActionCollectionReadAccess)
	add(unitRulesPath, h.resolveOutputsUnit, identity.ActionUnitReadAccess)
	return rows
}

// serveRule sets the service of c and the stable ID of its producer, and serves
// the call.
func (h *Handler) serveRule(w http.ResponseWriter, r *http.Request, c ruleCall, serve serveRuleFunc) error {
	c.service = h.outputSharing.Rules()
	if c.service == nil {
		return outputsharesvc.ErrMissingDependency
	}
	producer, err := h.ruleProducer(r, c.producer)
	if err != nil {
		return err
	}
	c.producer = producer
	return serve(w, r, &c)
}

func (h *Handler) writeRuleFailure(
	w http.ResponseWriter, r *http.Request, p identity.Principal, d refusal.Denial, err error,
) {
	if _, ok := classifySharingRule(err); ok {
		problem.Writer{Logger: h.logger, KeepDenied: nil, Classify: classifySharingRule}.Write(r.Context(), w, err)
		return
	}
	h.writeOutputSharingFailure(w, r, p, d, err)
}

func (h *Handler) ruleProducer(r *http.Request, obj identity.Object) (identity.Object, error) {
	switch {
	case obj.IsUnit():
		id := r.PathValue("unit_id")
		e, err := h.units.GetUnit(r.Context(), id)
		if err != nil {
			return identity.Object{}, err
		}
		current, err := unitObject(e)
		if err != nil || current != obj || e.UnitID != id {
			return identity.Object{}, outputshare.ErrUnknownObject
		}
		return obj.WithUnitID(id), nil
	case obj.IsCollection():
		if h.collections == nil {
			return identity.Object{}, outputshare.ErrUnknownObject
		}
		c, err := h.collections.Get(r.Context(), collectionRef(obj))
		if err != nil {
			return identity.Object{}, err
		}
		return obj.WithCollectionID(c.ID), nil
	case obj.IsNamespace():
		_, err := h.namespaces.Get(r.Context(), obj.Namespace())
		return obj, err
	default:
		return identity.Object{}, outputshare.ErrInvalid
	}
}

// ruleID reads the rule ID of the path.
func ruleID(r *http.Request) (outputshare.ID, error) {
	id := outputshare.ID(r.PathValue("rule_id"))
	// Check the rule ID against its allowlist at the boundary.
	// Defense in depth: RuleService and the store adapter check the
	// ID too; this check stays so that a service or an adapter that skips
	// its check cannot receive a hostile ID from this route.
	return id, id.Validate()
}

func (h *Handler) getRule(w http.ResponseWriter, r *http.Request, c *ruleCall) error {
	id, err := ruleID(r)
	if err != nil {
		return err
	}
	rule, err := c.service.Get(r.Context(), c.caller, c.producer, id)
	if err != nil {
		return err
	}
	h.writeRule(w, r, c, http.StatusOK, &rule)
	return nil
}

func (h *Handler) removeRule(w http.ResponseWriter, r *http.Request, c *ruleCall) error {
	id, err := ruleID(r)
	if err != nil {
		return err
	}
	if err := c.service.Remove(r.Context(), c.caller, c.producer, id, ruleEntry(r, c.caller, c.producer)); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func ruleEntry(r *http.Request, p identity.Principal, obj identity.Object) audit.Entry {
	return auditEntry(r, p, obj, identity.ActionUnitManageSharing, "")
}

func (h *Handler) listRules(w http.ResponseWriter, r *http.Request, c *ruleCall) error {
	rules, err := c.service.List(r.Context(), c.caller, c.producer)
	if err != nil {
		return err
	}
	// One read of the state serves each rule of the list.
	shares := make([]outputshare.Selection, 0, len(rules))
	for i := range rules {
		shares = append(shares, rules[i].Shares)
	}
	states := h.outputStates(r, c, shares...)
	out := sharingRuleList{Rules: make([]sharingRuleDocument, len(rules))}
	for i := range rules {
		out.Rules[i] = ruleDocument(&rules[i], states)
	}
	h.writeJSON(r.Context(), w, http.StatusOK, out)
	return nil
}

func (h *Handler) saveRule(w http.ResponseWriter, r *http.Request, c *ruleCall) error {
	var in sharingRuleRequest
	shares, err := readRuleBody(w, r, &in, &in.sharingRuleOutputs)
	if err != nil {
		return err
	}
	consumer, err := h.ruleConsumer(r, c.producer, in.Consumer)
	if err != nil {
		return err
	}
	asked := outputsharesvc.NewRule{Producer: c.producer, Consumer: consumer, Shares: shares}
	saved, err := c.service.Save(r.Context(), c.caller, asked, ruleEntry(r, c.caller, c.producer))
	if err != nil {
		return err
	}
	h.writeRule(w, r, c, http.StatusCreated, &saved)
	return nil
}

// replaceRule changes the outputs of a rule at the version of the If-Match
// header. The header is required, so a caller cannot undo a change of somebody
// else that it did not read. The request may carry the Idempotency-Key header.
func (h *Handler) replaceRule(w http.ResponseWriter, r *http.Request, c *ruleCall) error {
	// The answer is made in the transaction of the write, so it reads no store:
	// the states of the outputs are read before the write.
	var states outputsharesvc.OutputStates
	answer := func(result any) (idempotency.Answer, error) { return replacedRuleAnswer(result, states) }
	h.serveKeyed(w, r, h.keys, idempotent.Call{
		Principal: c.caller.Subject, Build: answer, SecretAnswer: nil, Required: false,
		Serve: func(w http.ResponseWriter, r *http.Request) {
			change, err := readRuleChange(w, r, c.producer)
			if err != nil {
				c.refuse(w, r, err)
				return
			}
			states = h.outputStates(r, c, change.Shares)
			rule, err := c.service.Replace(r.Context(), c.caller, change, ruleEntry(r, c.caller, c.producer))
			if err != nil {
				c.refuse(w, r, err)
				return
			}
			out, err := answer(rule)
			if err != nil {
				c.refuse(w, r, err)
				return
			}
			idempotent.Write(w, out)
		},
	})
	return nil
}

// readRuleChange reads the change of a rule of producer from the path, the
// If-Match header and the body.
func readRuleChange(w http.ResponseWriter, r *http.Request, producer identity.Object) (outputshare.Change, error) {
	id, err := ruleID(r)
	if err != nil {
		return outputshare.Change{}, err
	}
	version, err := ruleVersion(r)
	if err != nil {
		return outputshare.Change{}, err
	}
	var in sharingRuleOutputs
	shares, err := readRuleBody(w, r, &in, &in)
	if err != nil {
		return outputshare.Change{}, err
	}
	return outputshare.Change{Producer: producer, ID: id, Version: version, Shares: shares}, nil
}

func (h *Handler) ruleConsumer(
	r *http.Request,
	producer identity.Object,
	consumer string,
) (outputshare.Consumer, error) {
	obj, err := identity.ParseObject(consumer)
	if err != nil {
		return outputshare.Consumer{}, outputshare.ErrInvalid
	}
	c := outputshare.Consumer{Namespace: obj.Namespace(), Kind: "", ID: ""}
	// A remote reader must use the network API. Never resolve a reference
	// outside the producer namespace, even if both use the same database.
	if obj.Namespace() != producer.Namespace() {
		return outputshare.Consumer{}, outputshare.ErrInvalid
	}
	switch {
	case obj.IsNamespace():
		c.Kind = outputshare.ConsumerNamespace
	case obj.IsCollection():
		col, getErr := h.ruleProducer(r, obj)
		if getErr != nil {
			return outputshare.Consumer{}, getErr
		}
		c.Kind, c.ID = outputshare.ConsumerCollection, col.CollectionID()
	case obj.IsUnit():
		c.Kind = outputshare.ConsumerUnit
		c.ID, err = h.consumerUnitID(r, obj)
		if err != nil {
			return outputshare.Consumer{}, err
		}
	default:
		return outputshare.Consumer{}, outputshare.ErrInvalid
	}
	return c, c.Validate()
}

func classifySharingRule(err error) (problem.Problem, bool) {
	if tooLarge, ok := errors.AsType[*textbody.TooLargeError](err); ok {
		return problem.New(http.StatusRequestEntityTooLarge, errcode.RequestBodyTooLarge, tooLarge.Error(),
			errcode.Quantity("maxBytes", tooLarge.Limit)), true
	}
	if named, ok := errors.AsType[*ruleOutputsError](err); ok {
		return problem.Refused(named, http.StatusBadRequest, errcode.RequestBodyInvalid), true
	}
	switch {
	case errors.Is(err, errRuleVersionMissing):
		return problem.New(
			http.StatusPreconditionRequired,
			errcode.RequestPreconditionRequired,
			"This change needs the If-Match header. Read the rule with GET and send the value of its ETag header.",
		), true
	case errors.Is(err, errRuleVersionInvalid):
		return problem.New(
			http.StatusBadRequest,
			errcode.RequestIfMatchInvalid,
			`If-Match must be one stored version in quotes, for example "1"`,
		), true
	case errors.Is(err, outputshare.ErrConflict):
		return problem.New(
			http.StatusPreconditionFailed,
			errcode.RequestPreconditionFailed,
			"The rule changed since you read it. Read the rule with GET and send the request again.",
		), true
	case errors.Is(err, outputshare.ErrInvalid):
		return problem.New(
			http.StatusBadRequest,
			errcode.RequestBodyInvalid,
			"Invalid sharing rule. List the units with GET /api/dustpan/v1/namespaces/{namespace}/units and check the consumer.",
		), true
	case errors.Is(err, outputshare.ErrUnknownObject), errors.Is(err, outputshare.ErrNotFound):
		return problem.New(
			http.StatusNotFound,
			errcode.SharingRuleNotFound,
			"Sharing rule or object not found. List the rules with GET on the producer's sharing-rules path.",
		), true
	case errors.Is(err, outputshare.ErrAlreadyExists), errors.Is(err, outputshare.ErrLimit):
		return problem.New(
			http.StatusConflict,
			errcode.SharingRuleConflict,
			"The rule exists or the producer has 100 rules. List the rules with GET on the producer's sharing-rules path.",
		), true
	}
	return problem.Pass()
}

// consumerUnitID resolves a local reference before the write. The store
// checks that the ID still exists in the transaction that creates the rule.
func (h *Handler) consumerUnitID(r *http.Request, obj identity.Object) (string, error) {
	entries, err := h.units.ListUnits(r.Context(), obj.Namespace())
	if err != nil {
		return "", err
	}
	for i := range entries {
		e := &entries[i]
		if e.Namespace == obj.Namespace() && e.Tool == obj.Tool() && e.Name == obj.UnitName() {
			return e.UnitID, nil
		}
	}
	return "", outputshare.ErrUnknownObject
}
