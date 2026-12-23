package outputsharesvc

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// RuleService checks the action on the producer of each rule.
type RuleService struct {
	service *Service
	store   outputshare.Store
}

// Rules returns nil when the store keeps only the namespace setting.
func (s *Service) Rules() *RuleService {
	store, ok := s.settings.(outputshare.Store)
	if !ok {
		return nil
	}

	return &RuleService{service: s, store: store}
}

// List returns the rules of the producer in ID order.
func (s *RuleService) List(
	ctx context.Context,
	p identity.Principal,
	producer identity.Object,
) ([]outputshare.Rule, error) {
	var action identity.Action
	switch {
	case producer.IsUnit():
		action = identity.ActionUnitReadAccess
	case producer.IsCollection():
		action = identity.ActionCollectionReadAccess
	case producer.IsNamespace():
		action = identity.ActionNamespaceReadAccess
	default:
		return nil, fmt.Errorf("%w: sharing rule producer", outputshare.ErrInvalid)
	}

	if err := s.service.authorizer.Authorize(ctx, p, action, producer); err != nil {
		return nil, fmt.Errorf("authorize %s on %s: %w", action, producer, err)
	}

	rules, err := s.store.List(ctx, producer)
	if err != nil {
		return nil, fmt.Errorf("list sharing rules of %s: %w", producer, err)
	}

	return rules, nil
}

// Save makes a rule and writes its audit entry in the same transaction.
func (s *RuleService) Save(
	ctx context.Context,
	p identity.Principal,
	producer identity.Object,
	consumer outputshare.Consumer,
	by audit.Entry,
) (outputshare.Rule, error) {
	fence, err := s.writeFence(ctx, p, producer)
	if err != nil {
		return outputshare.Rule{}, err
	}

	rule := outputshare.Rule{
		ID:        outputshare.ID(ident.NewID("osr-")),
		Producer:  producer,
		Consumer:  consumer,
		CreatedBy: p.Subject,
		CreatedAt: s.service.now().UTC().Truncate(time.Millisecond),
		Shares:    outputshare.AllPlain(),
		Version:   1,
	}
	// Defense in depth: the handler checks the consumer and the store validates
	// each write. Check here too for callers that skip the handler.
	if err := rule.Validate(); err != nil {
		return outputshare.Rule{}, fmt.Errorf("save sharing rule: %w", err)
	}

	stampRule(&by, p, producer, &rule, rule.CreatedAt)
	by.Changes = []audit.Change{
		{Key: "output-sharing-rule", Old: nil, New: string(rule.ID), Layer: "", TakesEffect: ""},
	}

	if err := s.store.Put(ctx, rule, fence, by); err != nil {
		return outputshare.Rule{}, fmt.Errorf("save sharing rule on %s: %w", producer, err)
	}

	return rule, nil
}

// Remove looks up the consumer for the audit entry. Both the lookup and
// the removal match the rule ID and the producer of the request.
func (s *RuleService) Remove(
	ctx context.Context,
	p identity.Principal,
	producer identity.Object,
	id outputshare.ID,
	by audit.Entry,
) error {
	fence, err := s.writeFence(ctx, p, producer)
	if err != nil {
		return err
	}

	// Defense in depth: the HTTP handler and the store adapter check the ID
	// too; this check stays so that a new caller or an adapter that skips its
	// check cannot send a hostile ID to the store.
	if idErr := id.Validate(); idErr != nil {
		return fmt.Errorf("remove sharing rule of %s: %w", producer, idErr)
	}

	rule, err := s.store.Get(ctx, producer, id)
	if err != nil {
		return fmt.Errorf("read sharing rule of %s: %w", producer, err)
	}

	stampRule(&by, p, producer, &rule, s.service.now().UTC())
	old := string(id)
	by.Changes = []audit.Change{{Key: "output-sharing-rule", Old: &old, New: "", Layer: "", TakesEffect: ""}}
	if err := s.store.Delete(ctx, producer, id, fence, by); err != nil {
		return fmt.Errorf("remove sharing rule of %s: %w", producer, err)
	}

	return nil
}

func (s *RuleService) writeFence(
	ctx context.Context,
	p identity.Principal,
	producer identity.Object,
) (namespace.Fence, error) {
	if err := s.service.authorizer.Authorize(ctx, p, identity.ActionUnitManageSharing, producer); err != nil {
		return namespace.Fence{}, fmt.Errorf("authorize unit:manage-sharing on %s: %w", producer, err)
	}

	ns, err := s.service.namespaces.GetNamespace(ctx, producer.Namespace())
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("read namespace %s: %w", producer.Namespace(), err)
	}

	return ns.Fence(), nil
}

func stampRule(by *audit.Entry, p identity.Principal, producer identity.Object, rule *outputshare.Rule, at time.Time) {
	by.At = at
	by.Subject = p.Subject
	by.TokenID = p.TokenID
	by.Namespace = producer.Namespace()
	by.Object = producer.String()
	by.ObjectID = string(rule.ID)
	by.Action = string(identity.ActionUnitManageSharing)
	by.Kind = audit.KindChange
	by.Outcome = audit.OutcomeSuccess
	by.Reason = "output sharing consumer: " + rule.Consumer.String()
}
