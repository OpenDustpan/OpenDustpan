package gate_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ownershipStore is a gate.Store that holds one ownership rule and records each
// write. Any other call panics.
type ownershipStore struct {
	gate.Store

	writes []write
	stored *gate.OwnershipRule
	// replaced holds the rule that each replace names.
	replaced []gate.OwnershipRule
}

type recordedOwnership struct {
	gate.Objects[gate.OwnershipRule]

	store *ownershipStore
}

func (s *ownershipStore) OwnershipRules() gate.ReplaceObjects[gate.OwnershipRule] {
	return recordedOwnership{Objects: nil, store: s}
}

func (r recordedOwnership) Put(
	_ context.Context, rule gate.OwnershipRule, prev int64, f namespace.Fence, e audit.Entry,
) (int64, error) {
	rule.Version = prev + 1
	r.store.stored = &rule
	r.store.writes = append(r.store.writes, write{fence: f, entry: e, prev: prev})

	return prev + 1, nil
}

func (r recordedOwnership) Replace(
	ctx context.Context, next, stored gate.OwnershipRule, f namespace.Fence, e audit.Entry,
) (int64, error) {
	r.store.replaced = append(r.store.replaced, stored)

	return r.Put(ctx, next, stored.Version, f, e)
}

func (r recordedOwnership) Get(context.Context, gate.Scope, gate.ID) (gate.OwnershipRule, error) {
	if r.store.stored == nil {
		return gate.OwnershipRule{}, gate.ErrNotFound
	}

	return *r.store.stored, nil
}

func (r recordedOwnership) List(context.Context, gate.Scope) ([]gate.OwnershipRule, error) {
	if r.store.stored == nil {
		return nil, nil
	}

	return []gate.OwnershipRule{*r.store.stored}, nil
}

func (r recordedOwnership) Delete(_ context.Context, ref gate.ObjectRef, f namespace.Fence, e audit.Entry) error {
	r.store.writes = append(r.store.writes, write{fence: f, entry: e, prev: ref.Version})
	r.store.stored = nil

	return nil
}

var errNoSession = errors.New("no session")

func freshSession(context.Context) error { return nil }

func noSession(context.Context) error { return errNoSession }

// newOwnershipService returns a service with the real engine over a store that
// holds stored, at version 1. fresh is the
// check of the fresh authentication.
func newOwnershipService(
	t *testing.T, stored *gate.OwnershipRule, fresh func(context.Context) error,
) (*gate.ConfigService, *ownershipStore) {
	t.Helper()

	st := &ownershipStore{Store: nil, writes: nil, stored: stored, replaced: nil}

	svc, err := gate.NewConfigService(gate.ConfigServiceConfig{
		Store: st, Namespaces: fakeNamespaces{}, Approvers: fakeGroups{}, Users: fakeUsers{},
		Engine: cedargo.New(), LimitGroups: nil, Managers: nil,
		Fresh: fresh,
		Now:   configNow,
	})
	if err != nil {
		t.Fatalf("NewConfigService() = %v", err)
	}

	return svc, st
}

const scheduled = `context.source.kind == "schedule"`

// platformRule returns a rule that the fakes accept, with the stable IDs that
// the service sets.
func platformRule(when ...gate.OwnershipEntry) gate.OwnershipRule {
	r := ownershipRule(when...)
	r.Approvers.Groups, r.Approvers.GroupIDs = []string{"platform"}, []string{"id-platform"}

	return r
}

// TestOwnershipEntries proves at the service which writes need a fresh
// authentication. A refused write stores nothing.
func TestOwnershipEntries(t *testing.T) {
	t.Parallel()

	enforce := func(r gate.OwnershipRule) *gate.OwnershipRule { r.Mode = gate.ModeEnforce; return &r }
	at1 := func(r gate.OwnershipRule) *gate.OwnershipRule { r.Version = 1; return &r }

	higher := platformRule(never(destroys))
	higher.Count = 2

	for name, tt := range map[string]struct {
		stored *gate.OwnershipRule
		next   gate.OwnershipRule
		needs  bool
	}{
		"create with never entries":  {nil, platformRule(never(destroys)), false},
		"create in enforce mode":     {nil, *enforce(platformRule()), false},
		"create with an auto entry":  {nil, platformRule(never(destroys), auto(scheduled)), true},
		"tighten in evaluate mode":   {at1(platformRule(never(destroys))), higher, false},
		"tighten in enforce mode":    {at1(*enforce(platformRule(never(destroys)))), *enforce(higher), true},
		"evaluate to enforce":        {at1(platformRule()), *enforce(platformRule()), true},
		"weaken in evaluate mode":    {at1(higher), platformRule(never(destroys)), true},
		"never to auto":              {at1(platformRule(never(scheduled))), platformRule(auto(scheduled)), true},
		"auto moves above never":     {at1(platformRule(never(destroys), auto(scheduled))), platformRule(auto(scheduled), never(destroys)), true},
		"never before auto is gone":  {at1(platformRule(never(destroys), auto(scheduled))), platformRule(auto(scheduled)), true},
		"auto entry does not change": {at1(platformRule(auto(scheduled))), platformRule(auto(scheduled), never(destroys)), false},
	} {
		var prev int64
		if tt.stored != nil {
			prev = 1
		}

		svc, st := newOwnershipService(t, tt.stored, noSession)

		_, err := svc.PutOwnershipRule(t.Context(), tt.next, prev, callerEntry())
		if errors.Is(err, gate.ErrFreshRequired) != tt.needs || (err != nil) != tt.needs ||
			(len(st.writes) == 0) != tt.needs {
			t.Errorf("%s with no fresh authentication: PutOwnershipRule() = %v, %d writes; want a refusal: %v",
				name, err, len(st.writes), tt.needs)
		}

		svc, _ = newOwnershipService(t, tt.stored, freshSession)
		if _, err = svc.PutOwnershipRule(t.Context(), tt.next, prev, callerEntry()); err != nil {
			t.Errorf("%s with a fresh authentication: PutOwnershipRule() = %v", name, err)
		}
	}
}

// TestOwnershipEntriesAudit proves that the entry of a save names each auto entry
// that the save adds, and that the entry is valid for the longest conditions.
func TestOwnershipEntriesAudit(t *testing.T) {
	t.Parallel()

	long := scheduled + strings.Repeat(" ", gate.MaxConditionBytes-len(scheduled))
	when := append([]gate.OwnershipEntry{never(destroys)}, slices.Repeat([]gate.OwnershipEntry{auto(long)}, 19)...)

	old := never(destroys + strings.Repeat(" ", gate.MaxConditionBytes-len(destroys)))
	stored := platformRule(
		append([]gate.OwnershipEntry{never(destroys)}, slices.Repeat([]gate.OwnershipEntry{old}, 19)...)...,
	)
	stored.Version = 1

	svc, st := newOwnershipService(t, &stored, freshSession)
	if _, err := svc.PutOwnershipRule(t.Context(), platformRule(when...), 1, callerEntry()); err != nil {
		t.Fatalf("PutOwnershipRule() = %v", err)
	}

	e := st.writes[0].entry
	if err := e.Validate(); err != nil {
		t.Errorf("the entry is not valid: %v", err)
	}

	if e.Action != gate.AuditSetOwnershipRule || e.Object != "namespace/acme/ownership-rules/net-owners" {
		t.Errorf("entry: action %q, object %q", e.Action, e.Object)
	}

	keys := make([]string, 0, len(e.Changes))
	for _, c := range e.Changes {
		keys = append(keys, c.Key)
	}

	if len(keys) != 20 || !slices.Contains(keys, "ownership-rule/net-owners.when[1].auto") ||
		slices.Contains(keys, "ownership-rule/net-owners.when[0].auto") {
		t.Errorf("the changes have the keys %v, want the version and the entries 1 to 19", keys)
	}
}

// TestOwnershipEntriesRefusals sends hostile rules to the service. No refused
// rule reaches the store.
func TestOwnershipEntriesRefusals(t *testing.T) {
	t.Parallel()

	noScope, nobody := platformRule(), platformRule()
	noScope.Scope, noScope.ID = gate.Scope{}, "../x"
	nobody.Approvers.Groups = []string{"empty"}

	for name, tt := range map[string]struct {
		rule gate.OwnershipRule
		prev int64
		want error
		text string
	}{
		"no result":               {platformRule(gate.OwnershipEntry{If: "true", Result: ""}), 0, gate.ErrInvalid, "when[0] has no result"},
		"not Cedar":               {platformRule(never(destroys), never("a b")), 0, gate.ErrInvalid, "when[1]"},
		"second policy":           {platformRule(never("true }; permit (principal, action, resource) when { true")), 0, gate.ErrInvalid, "when[0]"},
		"unknown fact":            {platformRule(never("context.secret")), 0, gate.ErrInvalid, "when[0]"},
		"no check of the plan":    {platformRule(never("context.plan.destroy > 0")), 0, gate.ErrInvalid, "when[0]"},
		"plan under another name": {platformRule(never("(if true then context else context).plan.destroy > 0")), 0, gate.ErrInvalid, "directly after context"},
		"scope is empty":          {noScope, 0, gate.ErrInvalid, "scope"},
		"nobody can approve":      {nobody, 0, gate.ErrApprovers, ""},
		"many path set names": {
			platformRule(slices.Repeat([]gate.OwnershipEntry{never(pathNames(8))}, 9)...),
			0, gate.ErrLimit, "72 times, above 64",
		},
		"carriage return": {platformRule(auto("true // no\r|| true")), 0, gate.ErrInvalid, "when[0] holds a hidden character"},
		"missing rule":    {platformRule(), 4, gate.ErrNotFound, ""},
	} {
		svc, st := newOwnershipService(t, nil, freshSession)

		_, err := svc.PutOwnershipRule(t.Context(), tt.rule, tt.prev, callerEntry())
		if !errors.Is(err, tt.want) || !strings.Contains(err.Error(), tt.text) {
			t.Errorf("%s: PutOwnershipRule() = %v, want %v with the text %q", name, err, tt.want, tt.text)
		}

		if len(st.writes) != 0 {
			t.Errorf("%s: the refused rule reached the store", name)
		}
	}
}

// TestOwnershipDelete proves that a delete needs a fresh authentication and the
// stored version, and that a service with no check of the step refuses.
func TestOwnershipDelete(t *testing.T) {
	t.Parallel()

	stored := func() *gate.OwnershipRule { r := platformRule(); r.Version = 3; return &r }
	ref := gate.ObjectRef{Scope: gate.NamespaceScope("acme"), ID: "net-owners", Version: 3}

	svc, st := newOwnershipService(t, stored(), noSession)
	if err := svc.DeleteOwnershipRule(t.Context(), ref, callerEntry()); !errors.Is(err, gate.ErrFreshRequired) ||
		len(st.writes) != 0 {
		t.Errorf("DeleteOwnershipRule() with no fresh authentication = %v, %d writes", err, len(st.writes))
	}

	svc, st = newOwnershipService(t, stored(), freshSession)

	stale := ref
	stale.Version = 2

	if err := svc.DeleteOwnershipRule(t.Context(), stale, callerEntry()); !errors.Is(err, gate.ErrConflict) {
		t.Errorf("DeleteOwnershipRule() of another version = %v, want ErrConflict", err)
	}

	_, err := svc.PutOwnershipRule(t.Context(), platformRule(), 2, callerEntry())
	if !errors.Is(err, gate.ErrConflict) {
		t.Errorf("PutOwnershipRule() over another version = %v, want ErrConflict", err)
	}

	if err = svc.DeleteOwnershipRule(t.Context(), ref, callerEntry()); err != nil || len(st.writes) != 1 ||
		st.writes[0].entry.Action != gate.AuditDeleteOwnershipRule {
		t.Errorf("DeleteOwnershipRule() = %v, writes %+v", err, st.writes)
	}

	none, err := gate.NewConfigService(gate.ConfigServiceConfig{
		Store:       &ownershipStore{Store: nil, writes: nil, stored: stored(), replaced: nil},
		Namespaces:  fakeNamespaces{},
		Approvers:   fakeGroups{},
		Users:       fakeUsers{},
		Engine:      cedargo.New(),
		LimitGroups: nil,
		Managers:    nil,
		Fresh:       nil,
		Now:         configNow,
	})
	if err != nil {
		t.Fatalf("NewConfigService() = %v", err)
	}

	if err = none.DeleteOwnershipRule(t.Context(), ref, callerEntry()); !errors.Is(err, gate.ErrFreshRequired) {
		t.Errorf("DeleteOwnershipRule() of a service with no check = %v, want ErrFreshRequired", err)
	}
}

// pathNames returns a condition that names n path sets in a comment.
func pathNames(n int) string {
	var text strings.Builder

	text.WriteString("true //")

	for i := range n {
		fmt.Fprintf(&text, ` touches["s%d"]`, i)
	}

	return text.String()
}

// TestOwnershipPut proves that a replace names the rule that the step came from,
// that the stored rule holds the path sets that its entries read, and that the
// entry shows the old and the new condition as they are, with each line break.
func TestOwnershipPut(t *testing.T) {
	t.Parallel()

	const (
		always = "context.source.kind == \"schedule\" // only schedules\n\t|| true"
		reads  = `context.paths.available && context.paths.touches["net"]`
	)

	stored := platformRule(never(scheduled))
	stored.Version = 1
	next := platformRule(auto(always), never(reads), never(reads))
	next.Mode = gate.ModeEnforce

	svc, st := newOwnershipService(t, &stored, freshSession)

	if _, err := svc.PutOwnershipRule(t.Context(), next, 1, callerEntry()); err != nil {
		t.Fatalf("PutOwnershipRule() = %v", err)
	}

	if len(st.replaced) != 1 || st.replaced[0].Version != 1 || st.replaced[0].When[0] != never(scheduled) {
		t.Errorf("the write replaces %+v, want the stored rule", st.replaced)
	}

	if !slices.Equal(st.stored.Reads, []gate.ID{"net"}) {
		t.Errorf("reads = %v, want the path set net one time", st.stored.Reads)
	}

	wantOwnershipChanges(t, st.writes[0].entry, map[string][2]string{
		"ownership-rule/net-owners.mode":         {"evaluate", "enforce"},
		"ownership-rule/net-owners.when[0].auto": {"never: " + scheduled, always},
	})
}

// wantOwnershipChanges checks that e is valid and has each change of want, which
// gives the old and the new value for each key.
func wantOwnershipChanges(t *testing.T, e audit.Entry, want map[string][2]string) {
	t.Helper()

	for _, c := range e.Changes {
		if w, ok := want[c.Key]; ok && c.Old != nil && *c.Old == w[0] && c.New == w[1] {
			delete(want, c.Key)
		}
	}

	if len(want) != 0 {
		t.Errorf("the entry has the changes %+v, and not %v", e.Changes, want)
	}

	if err := e.Validate(); err != nil {
		t.Errorf("the entry is not valid: %v", err)
	}
}

// TestOwnershipReads proves that a read refuses a scope that holds no
// configuration and gives the current names of the approvers.
func TestOwnershipReads(t *testing.T) {
	t.Parallel()

	stored := platformRule()
	stored.Approvers.Groups = []string{"old-name"}

	svc, _ := newOwnershipService(t, &stored, noSession)

	if _, err := svc.OwnershipRules(t.Context(), gate.Scope{}); !errors.Is(err, gate.ErrInvalid) {
		t.Errorf("OwnershipRules(no scope) = %v, want ErrInvalid", err)
	}

	if _, err := svc.OwnershipRule(t.Context(), gate.Scope{}, "net-owners"); !errors.Is(err, gate.ErrInvalid) {
		t.Errorf("OwnershipRule(no scope) = %v, want ErrInvalid", err)
	}

	list, err := svc.OwnershipRules(t.Context(), stored.Scope)
	if err != nil || len(list) != 1 || !slices.Equal(list[0].Approvers.Groups, []string{"platform"}) {
		t.Errorf("OwnershipRules() = %+v, %v, want the current name platform", list, err)
	}

	one, err := svc.OwnershipRule(t.Context(), stored.Scope, "net-owners")
	if err != nil || !slices.Equal(one.Approvers.Groups, []string{"platform"}) {
		t.Errorf("OwnershipRule() = %+v, %v, want the current name platform", one, err)
	}
}
