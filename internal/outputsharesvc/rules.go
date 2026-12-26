package outputsharesvc

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	if err := s.authorizeRead(ctx, p, producer); err != nil {
		return nil, err
	}

	rules, err := s.store.List(ctx, producer)
	if err != nil {
		return nil, fmt.Errorf("list sharing rules of %s: %w", producer, err)
	}

	return rules, nil
}

// Get returns one rule of the producer. A rule of another producer gives
// outputshare.ErrNotFound, as an unknown one.
func (s *RuleService) Get(
	ctx context.Context,
	p identity.Principal,
	producer identity.Object,
	id outputshare.ID,
) (outputshare.Rule, error) {
	if err := s.authorizeRead(ctx, p, producer); err != nil {
		return outputshare.Rule{}, err
	}

	return s.stored(ctx, producer, id)
}

// ruleChangeKey is the key of the ID of the rule in an audit entry.
const ruleChangeKey = "output-sharing-rule"

// NewRule is a rule that a caller asks for.
type NewRule struct {
	Producer identity.Object
	Consumer outputshare.Consumer
	Shares   outputshare.Selection
}

// Save makes a rule and writes its audit entry in the same transaction.
func (s *RuleService) Save(
	ctx context.Context,
	p identity.Principal,
	asked NewRule,
	by audit.Entry,
) (outputshare.Rule, error) {
	fence, err := s.writeFence(ctx, p, asked.Producer)
	if err != nil {
		return outputshare.Rule{}, err
	}

	rule := outputshare.Rule{
		ID:        outputshare.ID(ident.NewID("osr-")),
		Producer:  asked.Producer,
		Consumer:  asked.Consumer,
		CreatedBy: p.Subject,
		CreatedAt: s.service.now().UTC().Truncate(time.Millisecond),
		Shares:    asked.Shares,
		Version:   1,
	}
	// Defense in depth: the handler checks the consumer and the names, and the
	// store validates each write. Check here too for callers that skip the
	// handler.
	if err := rule.Validate(); err != nil {
		return outputshare.Rule{}, fmt.Errorf("save sharing rule: %w", err)
	}

	stampRule(&by, p, &rule, rule.CreatedAt)
	by.Changes = append([]audit.Change{
		{Key: ruleChangeKey, Old: nil, New: string(rule.ID), Layer: "", TakesEffect: ""},
	}, selectionChanges(nil, &rule.Shares)...)

	if err := s.store.Put(ctx, rule, fence, by); err != nil {
		return outputshare.Rule{}, fmt.Errorf("save sharing rule on %s: %w", asked.Producer, err)
	}

	return rule, nil
}

// Replace sets the outputs that a rule shares, and writes the audit entry with
// the lists before and after in the same transaction. It returns
// outputshare.ErrConflict when the rule has another version than c.Version.
func (s *RuleService) Replace(
	ctx context.Context,
	p identity.Principal,
	c outputshare.Change,
	by audit.Entry,
) (outputshare.Rule, error) {
	fence, err := s.writeFence(ctx, p, c.Producer)
	if err != nil {
		return outputshare.Rule{}, err
	}

	// Defense in depth: the handler and the store check the selection too. This
	// check stays so that a caller that skips the handler cannot change a rule
	// to one that shares nothing.
	if err = c.Shares.Validate(); err != nil {
		return outputshare.Rule{}, fmt.Errorf("change sharing rule of %s: %w", c.Producer, err)
	}

	old, err := s.stored(ctx, c.Producer, c.ID)
	if err != nil {
		return outputshare.Rule{}, err
	}

	// The store checks the version again in the transaction of the write. So the
	// lists before the change, which this entry holds, are those of c.Version.
	if old.Version != c.Version {
		return outputshare.Rule{}, fmt.Errorf("change sharing rule of %s: %w", c.Producer, outputshare.ErrConflict)
	}

	stampRule(&by, p, &old, s.service.now().UTC())
	id := string(old.ID)
	by.Changes = append([]audit.Change{
		{Key: ruleChangeKey, Old: &id, New: id, Layer: "", TakesEffect: ""},
	}, selectionChanges(&old.Shares, &c.Shares)...)

	rule, err := s.store.Replace(ctx, c, fence, by)
	if err != nil {
		return outputshare.Rule{}, fmt.Errorf("change sharing rule of %s: %w", c.Producer, err)
	}

	return rule, nil
}

// Remove looks up the consumer and the outputs for the audit entry. Both the lookup and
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

	// The store removes the rule only at the version that was read, so the entry
	// names what the removed rule shared. A change that comes between the read and
	// the delete makes the entry wrong, and the next attempt reads the rule again.
	for attempt := 1; ; attempt++ {
		err = s.removeOnce(ctx, p, &removal{producer: producer, id: id, fence: fence, by: by})
		if attempt == removeAttempts || !errors.Is(err, outputshare.ErrConflict) {
			return err
		}
	}
}

// removeAttempts is the number of times that Remove reads the rule again after
// a change by somebody else.
const removeAttempts = 5

type removal struct {
	producer identity.Object
	id       outputshare.ID
	fence    namespace.Fence
	by       audit.Entry
}

func (s *RuleService) removeOnce(ctx context.Context, p identity.Principal, r *removal) error {
	rule, err := s.stored(ctx, r.producer, r.id)
	if err != nil {
		return err
	}

	by := r.by
	stampRule(&by, p, &rule, s.service.now().UTC())
	old := string(r.id)
	by.Changes = append([]audit.Change{
		{Key: ruleChangeKey, Old: &old, New: "", Layer: "", TakesEffect: ""},
	}, selectionChanges(&rule.Shares, nil)...)
	gone := outputshare.Removal{Producer: r.producer, ID: r.id, Version: rule.Version}
	if err := s.store.Delete(ctx, gone, r.fence, by); err != nil {
		return fmt.Errorf("remove sharing rule of %s: %w", r.producer, err)
	}

	return nil
}

// authorizeRead checks the action that reads who has access to the producer.
func (s *RuleService) authorizeRead(ctx context.Context, p identity.Principal, producer identity.Object) error {
	var action identity.Action
	switch {
	case producer.IsUnit():
		action = identity.ActionUnitReadAccess
	case producer.IsCollection():
		action = identity.ActionCollectionReadAccess
	case producer.IsNamespace():
		action = identity.ActionNamespaceReadAccess
	default:
		return fmt.Errorf("%w: sharing rule producer", outputshare.ErrInvalid)
	}

	if err := s.service.authorizer.Authorize(ctx, p, action, producer); err != nil {
		return fmt.Errorf("authorize %s on %s: %w", action, producer, err)
	}

	return nil
}

// stored reads the rule id of the producer.
func (s *RuleService) stored(
	ctx context.Context, producer identity.Object, id outputshare.ID,
) (outputshare.Rule, error) {
	// Defense in depth: the HTTP handler and the store adapter check the ID
	// too; this check stays so that a new caller or an adapter that skips its
	// check cannot send a hostile ID to the store.
	if err := id.Validate(); err != nil {
		return outputshare.Rule{}, fmt.Errorf("sharing rule of %s: %w", producer, err)
	}

	rule, err := s.store.Get(ctx, producer, id)
	if err != nil {
		return outputshare.Rule{}, fmt.Errorf("read sharing rule of %s: %w", producer, err)
	}

	return rule, nil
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

func stampRule(by *audit.Entry, p identity.Principal, rule *outputshare.Rule, at time.Time) {
	by.At = at
	by.Subject = p.Subject
	by.TokenID = p.TokenID
	by.Namespace = rule.Producer.Namespace()
	by.Object = rule.Producer.String()
	by.ObjectID = string(rule.ID)
	by.Action = string(identity.ActionUnitManageSharing)
	by.Kind = audit.KindChange
	by.Outcome = audit.OutcomeSuccess
	by.Reason = "output sharing consumer: " + rule.Consumer.String()
}

// eachPlainText stands for the list of plain outputs of a rule that shares each
// of them. A name is always in quotes, so no name can look like this text.
const eachPlainText = "each plain output"

// selectionChanges returns the two lists of a rule before and after a write. A
// nil selection is a rule that does not exist.
func selectionChanges(before, after *outputshare.Selection) []audit.Change {
	change := func(key string, text func(s *outputshare.Selection) string) audit.Change {
		c := audit.Change{Key: key, Old: nil, New: "", Layer: "", TakesEffect: ""}

		if before != nil {
			old := text(before)
			c.Old = &old
		}

		if after != nil {
			c.New = text(after)
		}

		return c
	}

	return []audit.Change{
		change("outputs", func(s *outputshare.Selection) string {
			if s.SharesEachPlain() {
				return eachPlainText
			}

			return nameLines(s.Plain())
		}),
		change("secret-outputs", func(s *outputshare.Selection) string { return nameLines(s.Secret()) }),
	}
}

// nameLines returns one line for each name, in the form that an audit entry of a
// read has.
func nameLines(names []string) string {
	lines := make([]string, len(names))
	for i, name := range names {
		lines[i] = entryName(name)
	}

	return strings.Join(lines, "\n")
}
