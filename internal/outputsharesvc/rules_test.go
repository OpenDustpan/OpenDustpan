package outputsharesvc_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

type ruleStore struct {
	outputshare.Store

	rule              outputshare.Rule
	entries           []audit.Entry
	fence             namespace.Fence
	writeErr, readErr error
}

func (s *ruleStore) Put(_ context.Context, rule outputshare.Rule, fence namespace.Fence, e audit.Entry) error {
	if s.writeErr != nil {
		return s.writeErr
	}

	s.rule, s.fence = rule, fence
	s.entries = append(s.entries, e)
	return nil
}

func (s *ruleStore) Get(_ context.Context, obj identity.Object, id outputshare.ID) (outputshare.Rule, error) {
	if s.readErr != nil {
		return outputshare.Rule{}, s.readErr
	}

	if obj != s.rule.Producer || id != s.rule.ID {
		return outputshare.Rule{}, outputshare.ErrNotFound
	}

	return s.rule, nil
}

func (s *ruleStore) Delete(
	ctx context.Context,
	r outputshare.Removal,
	fence namespace.Fence,
	e audit.Entry,
) error {
	rule, err := s.Get(ctx, r.Producer, r.ID)
	if err != nil {
		return err
	}

	if rule.Version != r.Version {
		return outputshare.ErrConflict
	}

	var empty outputshare.Rule

	return s.Put(ctx, empty, fence, e)
}

func (s *ruleStore) Replace(
	ctx context.Context, c outputshare.Change, fence namespace.Fence, e audit.Entry,
) (outputshare.Rule, error) {
	rule, err := s.Get(ctx, c.Producer, c.ID)
	if err != nil {
		return outputshare.Rule{}, err
	}

	if rule.Version != c.Version {
		return outputshare.Rule{}, outputshare.ErrConflict
	}

	rule.Shares, rule.Version = c.Shares, rule.Version+1

	return rule, s.Put(ctx, rule, fence, e)
}

func (s *ruleStore) List(_ context.Context, _ identity.Object) ([]outputshare.Rule, error) {
	return []outputshare.Rule{s.rule}, s.readErr
}

type ruleGrant struct {
	action identity.Action
	object identity.Object
}

func (g ruleGrant) Authorize(_ context.Context, _ identity.Principal, a identity.Action, o identity.Object) error {
	if g.action == a && g.object == o {
		return nil
	}

	return identity.ErrDenied
}

func ruleService(t *testing.T, store outputshare.Store, auth outputsharesvc.Authorizer) *outputsharesvc.RuleService {
	t.Helper()
	svc, err := outputsharesvc.New(
		outputsharesvc.Config{Settings: store, Namespaces: fakeNamespaces{}, Authorizer: auth, Now: time.Now},
	)
	if err != nil {
		t.Fatal(err)
	}

	rules := svc.Rules()
	if rules == nil {
		t.Fatal("the test store does not provide sharing rules")
	}
	return rules
}

func newRule(producer identity.Object, consumer outputshare.Consumer) outputsharesvc.NewRule {
	return outputsharesvc.NewRule{Producer: producer, Consumer: consumer, Shares: outputshare.AllPlain()}
}

func namespaceConsumer() outputshare.Consumer {
	return outputshare.Consumer{Kind: outputshare.ConsumerNamespace, Namespace: "acme", ID: ""}
}

func TestRuleServiceNeedsManageSharing(t *testing.T) {
	t.Parallel()

	obj := producerAcme().Unit
	for _, grant := range []ruleGrant{
		{action: identity.ActionUnitReadAccess, object: obj},
		{action: identity.ActionUnitManageSharing, object: obj.WithUnitID("ws-2")},
	} {
		store := new(ruleStore)
		svc := ruleService(t, store, grant)
		_, err := svc.Save(t.Context(), alice(), newRule(obj, namespaceConsumer()), hostileEntry())
		if !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("save: %v", err)
		}
		err = svc.Remove(t.Context(), alice(), obj, "osr-1", hostileEntry())
		if !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("remove: %v", err)
		}

		if len(store.entries) != 0 {
			t.Fatal("denied write reached the store")
		}
	}
}

func TestRuleServiceHostile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		action            identity.Action
		producer, sibling identity.Object
	}{
		{identity.ActionUnitReadAccess, producerAcme().Unit, producerAcme().Unit.WithUnitID("ws-2")},
		{
			identity.ActionCollectionReadAccess,
			identity.CollectionObject("acme", "one").WithCollectionID("col-1"),
			identity.CollectionObject("acme", "two").WithCollectionID("col-2"),
		},
		{identity.ActionNamespaceReadAccess, identity.NamespaceObject("acme"), identity.NamespaceObject("other")},
	} {
		svc := ruleService(t, new(ruleStore), ruleGrant{action: tc.action, object: tc.producer})
		got, err := svc.List(t.Context(), alice(), tc.sibling)
		if !errors.Is(err, identity.ErrDenied) || len(got) != 0 {
			t.Fatalf("list sibling %s: %v %v", tc.sibling, got, err)
		}

		if _, err := svc.List(t.Context(), alice(), tc.producer); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRuleServiceBindsRemovalToTheProducer(t *testing.T) {
	t.Parallel()

	store := new(ruleStore)
	svc := ruleService(t, store, new(denyAuthorizer))
	obj := producerAcme().Unit
	rule, err := svc.Save(t.Context(), alice(), newRule(obj, namespaceConsumer()), hostileEntry())
	if err != nil {
		t.Fatal(err)
	}
	err = svc.Remove(t.Context(), alice(), obj.WithUnitID("ws-2"), rule.ID, hostileEntry())
	if !errors.Is(err, outputshare.ErrNotFound) || !reflect.DeepEqual(store.rule, rule) {
		t.Fatalf("remove on sibling: %v", err)
	}

	if err = svc.Remove(t.Context(), alice(), obj, rule.ID, hostileEntry()); err != nil {
		t.Fatal(err)
	}

	if len(store.entries) != 2 || store.fence != (namespace.Fence{Namespace: "acme", FailoverVersion: 7}) {
		t.Fatalf("writes: %d, fence: %v", len(store.entries), store.fence)
	}

	checkRuleEntries(t, store.entries, obj, rule.ID)
}

func checkRuleEntries(t *testing.T, entries []audit.Entry, obj identity.Object, id outputshare.ID) {
	t.Helper()
	for i := range entries {
		e := &entries[i]
		if e.Object != obj.String() || e.Namespace != "acme" || e.Subject != "alice" || e.ObjectID != string(id) ||
			!strings.Contains(e.Reason, namespaceConsumer().String()) ||
			e.Action != string(identity.ActionUnitManageSharing) ||
			e.At.IsZero() {
			t.Fatalf("audit: %+v", e)
		}
	}
}

func TestRuleServiceFailsClosedOnAStoreError(t *testing.T) {
	t.Parallel()

	store := new(ruleStore)
	svc := ruleService(t, store, new(denyAuthorizer))
	obj := producerAcme().Unit
	fault := namespace.ErrFenced
	store.writeErr = fault
	got, err := svc.Save(t.Context(), alice(), newRule(obj, namespaceConsumer()), hostileEntry())
	if !errors.Is(err, fault) || got.ID != "" {
		t.Fatalf("save: %v %v", got, err)
	}
	store.writeErr = nil
	rule, err := svc.Save(t.Context(), alice(), newRule(obj, namespaceConsumer()), hostileEntry())
	if err != nil {
		t.Fatal(err)
	}
	store.writeErr = fault
	err = svc.Remove(t.Context(), alice(), obj, rule.ID, hostileEntry())
	if !errors.Is(err, fault) || !reflect.DeepEqual(store.rule, rule) {
		t.Fatalf("delete: %v", err)
	}
	store.readErr = fault
	store.writeErr = nil
	err = svc.Remove(t.Context(), alice(), obj, rule.ID, hostileEntry())
	if !errors.Is(err, fault) || !reflect.DeepEqual(store.rule, rule) {
		t.Fatalf("get: %v", err)
	}
	listed, listErr := svc.List(t.Context(), alice(), obj)
	if !errors.Is(listErr, fault) || len(listed) != 0 {
		t.Fatalf("list: %v %v", listed, listErr)
	}
}

func TestRuleServiceRefusesInvalidConsumers(t *testing.T) {
	t.Parallel()

	store := new(ruleStore)
	svc := ruleService(t, store, new(denyAuthorizer))
	for _, consumer := range []outputshare.Consumer{
		{Kind: outputshare.ConsumerNamespace, Namespace: "other", ID: ""},
		{Kind: outputshare.ConsumerUnit, Namespace: "other", ID: "ws-2"},
		{Kind: outputshare.ConsumerCollection, Namespace: "other", ID: "col-2"},
		{Kind: "principal", Namespace: "acme", ID: "alice"},
		{Kind: outputshare.ConsumerUnit, Namespace: "other", ID: "bad/id"},
		{Kind: outputshare.ConsumerCollection, Namespace: "acme", ID: ""},
	} {
		_, err := svc.Save(t.Context(), alice(), newRule(producerAcme().Unit, consumer), hostileEntry())
		if !errors.Is(err, outputshare.ErrInvalid) {
			t.Fatalf("save for %s: %v", consumer, err)
		}
	}

	if len(store.entries) != 0 {
		t.Fatal("invalid consumer reached the store")
	}
}

// TestRuleServiceRefusesABadRuleID gives the fake store a rule with each
// hostile ID, so that the store accepts the ID. Only the check of the service
// can refuse the removal.
func TestRuleServiceRefusesABadRuleID(t *testing.T) {
	t.Parallel()

	obj := producerAcme().Unit
	for _, id := range []outputshare.ID{
		"", "../rule", "Rule", "rule id", "rule%2F1", "rule\n1", outputshare.ID(strings.Repeat("a", outputshare.MaxIDBytes+1)),
	} {
		rule := outputshare.Rule{
			CreatedAt: time.Time{},
			ID:        id,
			CreatedBy: "",
			Producer:  obj,
			Consumer:  namespaceConsumer(),
			Shares:    outputshare.AllPlain(),
			Version:   1,
		}
		store := &ruleStore{
			Store:    nil,
			rule:     rule,
			entries:  nil,
			fence:    namespace.Fence{Namespace: "", FailoverVersion: 0},
			writeErr: nil,
			readErr:  nil,
		}
		svc := ruleService(t, store, new(denyAuthorizer))
		err := svc.Remove(t.Context(), alice(), obj, id, hostileEntry())
		if !errors.Is(err, outputshare.ErrInvalid) {
			t.Fatalf("remove %q: %v", id, err)
		}

		if len(store.entries) != 0 || store.rule.ID != id {
			t.Fatalf("remove %q reached the store", id)
		}
	}
}
