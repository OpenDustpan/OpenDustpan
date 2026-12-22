package inventory

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

const (
	namespaceRulesPath  = namespacePath + "/sharing-rules"
	collectionRulesPath = namespacePath + "/collections/{collection}/sharing-rules"
	unitRulesPath       = namespacePath + "/units/{unit_id}/sharing-rules"
	oneRuleSuffix       = "/{rule_id}"
)

func (h *Handler) sharingRuleRoutes() []Route {
	var rows []Route
	add := func(path string, resolve ObjectResolver, read identity.Action) {
		for _, row := range []struct {
			method, suffix string
			action         identity.Action
		}{
			{http.MethodGet, "", read},
			{http.MethodPost, "", identity.ActionUnitManageSharing},
			{http.MethodGet, oneRuleSuffix, read},
			{http.MethodPut, oneRuleSuffix, identity.ActionUnitManageSharing},
			{http.MethodDelete, oneRuleSuffix, identity.ActionUnitManageSharing},
		} {
			method, target, action := row.method, path+row.suffix, row.action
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
						h.serveRule(
							w,
							r,
							p,
							refusal.Denial{Action: action, Object: obj, Reason: "", ReasonWithin: nil, Window: 0},
						)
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

func (h *Handler) serveRule(w http.ResponseWriter, r *http.Request, p identity.Principal, d refusal.Denial) {
	producer, err := h.ruleProducer(r, d.Object)
	if err == nil {
		err = h.applyRule(w, r, p, producer)
	}
	if err != nil {
		if _, ok := classifySharingRule(err); ok {
			problem.Writer{Logger: h.logger, KeepDenied: nil, Classify: classifySharingRule}.Write(r.Context(), w, err)
			return
		}
		h.writeOutputSharingFailure(w, r, p, d, err)
	}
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

func (h *Handler) applyRule(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) error {
	svc, ctx := h.outputSharing.Rules(), r.Context()
	if svc == nil {
		return outputsharesvc.ErrMissingDependency
	}
	id := outputshare.ID(r.PathValue("rule_id"))
	if id == "" {
		if r.Method == http.MethodGet {
			return h.listRules(w, r, p, obj)
		}

		return h.saveRule(w, r, p, obj)
	}
	// Check the rule ID against its allowlist at the boundary.
	// Defense in depth: RuleService and the store adapter check the
	// ID too; this check stays so that a service or an adapter that skips
	// its check cannot receive a hostile ID from this route.
	if err := id.Validate(); err != nil {
		return err
	}
	switch r.Method {
	case http.MethodGet:
		rule, err := svc.Get(ctx, p, obj, id)
		if err != nil {
			return err
		}
		h.writeRule(w, r, p, http.StatusOK, &rule)
		return nil
	case http.MethodPut:
		return h.replaceRule(w, r, p, obj, id)
	default:
		if err := svc.Remove(ctx, p, obj, id, ruleEntry(r, p, obj)); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
}

func ruleEntry(r *http.Request, p identity.Principal, obj identity.Object) audit.Entry {
	return auditEntry(r, p, obj, identity.ActionUnitManageSharing, "")
}

func (h *Handler) listRules(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) error {
	rules, err := h.outputSharing.Rules().List(r.Context(), p, obj)
	if err != nil {
		return err
	}
	// One read of the state serves each rule of the list.
	states := h.outputStates(r, p, rules, obj)
	out := sharingRuleList{Rules: make([]sharingRuleDocument, len(rules))}
	for i := range rules {
		out.Rules[i] = ruleDocument(&rules[i], states)
	}
	h.writeJSON(r.Context(), w, http.StatusOK, out)
	return nil
}

func (h *Handler) saveRule(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) error {
	var in sharingRuleRequest
	shares, err := readRuleBody(w, r, &in, &in.sharingRuleOutputs)
	if err != nil {
		return err
	}
	c, err := h.ruleConsumer(r, obj, in.Consumer)
	if err != nil {
		return err
	}
	asked := outputsharesvc.NewRule{Producer: obj, Consumer: c, Shares: shares}
	saved, err := h.outputSharing.Rules().Save(r.Context(), p, asked, ruleEntry(r, p, obj))
	if err != nil {
		return err
	}
	h.writeRule(w, r, p, http.StatusCreated, &saved)
	return nil
}

// replaceRule changes the outputs of a rule at the version of the If-Match
// header. The header is required, so a caller cannot undo a change of somebody
// else that it did not read.
func (h *Handler) replaceRule(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, id outputshare.ID,
) error {
	version, err := ruleVersion(r)
	if err != nil {
		return err
	}
	var in sharingRuleOutputs
	shares, err := readRuleBody(w, r, &in, &in)
	if err != nil {
		return err
	}
	c := outputshare.Change{Producer: obj, ID: id, Version: version, Shares: shares}
	rule, err := h.outputSharing.Rules().Replace(r.Context(), p, c, ruleEntry(r, p, obj))
	if err != nil {
		return err
	}
	h.writeRule(w, r, p, http.StatusOK, &rule)
	return nil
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
			"The rule changed since you read it. Read the rule with GET and send the change again.",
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
