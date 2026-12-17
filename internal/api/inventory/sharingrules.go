package inventory

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

const (
	namespaceRulesPath  = namespacePath + "/sharing-rules"
	collectionRulesPath = namespacePath + "/collections/{collection}/sharing-rules"
	unitRulesPath       = namespacePath + "/units/{unit_id}/sharing-rules"
	removeRuleSuffix    = "/{rule_id}"
)

type sharingRuleRequest struct {
	Consumer string `dustpan:"required" json:"consumer"`
}

type ruleConsumer struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	ID        string `json:"id"`
}

type sharingRuleDocument struct {
	ID       string       `json:"id"`
	Consumer ruleConsumer `json:"consumer"`
}

type sharingRuleList struct {
	Rules []sharingRuleDocument `json:"rules"`
}

func ruleDocument(r *outputshare.Rule) sharingRuleDocument {
	return sharingRuleDocument{
		ID: string(r.ID),
		Consumer: ruleConsumer{
			Kind:      string(r.Consumer.Kind),
			Namespace: r.Consumer.Namespace.String(),
			ID:        r.Consumer.ID,
		},
	}
}

func (h *Handler) sharingRuleRoutes() []Route {
	var rows []Route
	add := func(path string, resolve ObjectResolver, read identity.Action) {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			action, target := identity.ActionUnitManageSharing, path
			if method == http.MethodGet {
				action = read
			}
			if method == http.MethodDelete {
				target += removeRuleSuffix
			}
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
	if r.Method == http.MethodGet {
		rules, err := svc.List(ctx, p, obj)
		if err != nil {
			return err
		}
		out := sharingRuleList{Rules: make([]sharingRuleDocument, len(rules))}
		for i := range rules {
			out.Rules[i] = ruleDocument(&rules[i])
		}
		h.writeJSON(ctx, w, http.StatusOK, out)
		return nil
	}
	entry := auditEntry(r, p, obj, identity.ActionUnitManageSharing, "")
	if r.Method == http.MethodDelete {
		id := outputshare.ID(r.PathValue("rule_id"))
		// Check the rule ID against its allowlist at the boundary.
		// Defense in depth: RuleService.Remove and the store adapter check the
		// ID too; this check stays so that a service or an adapter that skips
		// its check cannot receive a hostile ID from this route.
		if err := id.Validate(); err != nil {
			return err
		}
		if err := svc.Remove(ctx, p, obj, id, entry); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	c, err := h.ruleConsumer(w, r, obj)
	if err != nil {
		return err
	}
	saved, err := svc.Save(ctx, p, obj, c, entry)
	if err != nil {
		return err
	}
	h.writeJSON(ctx, w, http.StatusCreated, ruleDocument(&saved))
	return nil
}

func (h *Handler) ruleConsumer(
	w http.ResponseWriter,
	r *http.Request,
	producer identity.Object,
) (outputshare.Consumer, error) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxOutputSharingBodyBytes))
	dec.DisallowUnknownFields()
	var in sharingRuleRequest
	if dec.Decode(&in) != nil || !errors.Is(dec.Decode(&struct{}{}), io.EOF) {
		return outputshare.Consumer{}, outputshare.ErrInvalid
	}
	obj, err := identity.ParseObject(in.Consumer)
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
	switch {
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
