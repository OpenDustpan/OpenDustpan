package outputsharesvc_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

func onlyNamed(t *testing.T, plain, secret []string) outputshare.Selection {
	t.Helper()

	s, err := outputshare.OnlyNamed(plain, secret)
	if err != nil {
		t.Fatalf("OnlyNamed: %v", err)
	}

	return s
}

func namedRule(t *testing.T, plain, secret []string) outputsharesvc.NewRule {
	t.Helper()

	asked := newRule(producerAcme().Unit, namespaceConsumer())
	asked.Shares = onlyNamed(t, plain, secret)

	return asked
}

// wantChange requires the texts of one change of the entry. A nil old text means
// that the entry has none.
func wantChange(t *testing.T, e *audit.Entry, key string, before *string, after string) {
	t.Helper()

	for _, c := range e.Changes {
		if c.Key == key {
			if !reflect.DeepEqual(c.Old, before) || c.New != after {
				t.Errorf("change %s = %+v, want the new text %q", key, c, after)
			}

			return
		}
	}

	t.Errorf("the entry has no change %q: %+v", key, e.Changes)
}

// TestReplaceRuleEntries proves the lists in the entry of a save, a change and a
// removal.
func TestReplaceRuleEntries(t *testing.T) {
	t.Parallel()

	store := new(ruleStore)
	svc := ruleService(t, store, new(denyAuthorizer))

	rule, err := svc.Save(
		t.Context(),
		alice(),
		namedRule(t, []string{"vpc", "a\"b"}, []string{"token"}),
		hostileEntry(),
	)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	c := outputshare.Change{Producer: rule.Producer, ID: rule.ID, Version: 1, Shares: outputshare.AllPlain()}

	changed, err := svc.Replace(t.Context(), alice(), c, hostileEntry())
	if err != nil || changed.Version != 2 || !changed.Shares.SharesEachPlain() {
		t.Fatalf("Replace = %+v, %v, want version 2 that shares each plain output", changed, err)
	}

	if err := svc.Remove(t.Context(), alice(), rule.Producer, rule.ID, hostileEntry()); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	if len(store.entries) != 3 {
		t.Fatalf("%d entries, want 3", len(store.entries))
	}

	names, hidden, each, none, id := `"a\"b"`+"\n"+`"vpc"`, `"token"`, "each plain output", "", string(rule.ID)
	save, replace, remove := &store.entries[0], &store.entries[1], &store.entries[2]

	wantChange(t, save, "output-sharing-rule", nil, id)
	wantChange(t, save, "outputs", nil, names)
	wantChange(t, save, "secret-outputs", nil, hidden)
	wantChange(t, replace, "output-sharing-rule", &id, id)
	wantChange(t, replace, "outputs", &names, each)
	wantChange(t, replace, "secret-outputs", &hidden, "")
	wantChange(t, remove, "output-sharing-rule", &id, "")
	wantChange(t, remove, "outputs", &each, "")
	wantChange(t, remove, "secret-outputs", &none, "")

	checkRuleEntries(t, store.entries, rule.Producer, rule.ID)
}

// busyRules is a store where somebody else changes the rule before the first
// changes deletes.
type busyRules struct {
	*ruleStore

	shares  outputshare.Selection
	changes int
}

func (s *busyRules) Delete(ctx context.Context, r outputshare.Removal, fence namespace.Fence, e audit.Entry) error {
	if s.changes > 0 {
		s.changes--
		s.rule.Version++
		s.rule.Shares = s.shares
	}

	return s.ruleStore.Delete(ctx, r, fence, e)
}

// TestRemoveNamesWhatTheRuleShared changes the rule between the read and the
// delete. The entry names the outputs of the rule that the store removed.
func TestRemoveNamesWhatTheRuleShared(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		changes int
		want    error
	}{{1, nil}, {4, nil}, {5, outputshare.ErrConflict}} {
		store := &busyRules{
			ruleStore: new(ruleStore), shares: onlyNamed(t, []string{"vpc"}, []string{"db_password"}), changes: 0,
		}
		svc := ruleService(t, store, new(denyAuthorizer))

		rule, err := svc.Save(t.Context(), alice(), newRule(producerAcme().Unit, namespaceConsumer()), hostileEntry())
		if err != nil {
			t.Fatalf("Save: %v", err)
		}

		store.changes = tc.changes

		err = svc.Remove(t.Context(), alice(), rule.Producer, rule.ID, hostileEntry())
		if !errors.Is(err, tc.want) {
			t.Fatalf("Remove after %d changes = %v, want %v", tc.changes, err, tc.want)
		}

		if tc.want != nil {
			if len(store.entries) != 1 || store.rule.ID != rule.ID {
				t.Fatalf("a refused Remove wrote %d entries and left %+v", len(store.entries), store.rule)
			}

			continue
		}

		plain, secret := `"vpc"`, `"db_password"`
		wantChange(t, &store.entries[1], "outputs", &plain, "")
		wantChange(t, &store.entries[1], "secret-outputs", &secret, "")
	}
}

// TestReplaceRuleAuthority sends each change that the service must refuse. The
// rule and the entries stay as they were.
func TestReplaceRuleAuthority(t *testing.T) {
	t.Parallel()

	obj := producerAcme().Unit
	saved := outputshare.Rule{
		CreatedAt: hostileEntry().At, ID: "osr-1", CreatedBy: "alice", Producer: obj,
		Consumer: namespaceConsumer(), Shares: outputshare.AllPlain(), Version: 3,
	}
	good := outputshare.Change{Producer: obj, ID: "osr-1", Version: 3, Shares: onlyNamed(t, []string{"vpc"}, nil)}
	manage := ruleGrant{action: identity.ActionUnitManageSharing, object: obj}

	with := func(change func(c *outputshare.Change)) outputshare.Change {
		c := good
		change(&c)

		return c
	}

	for _, tt := range []struct {
		name   string
		auth   outputsharesvc.Authorizer
		change outputshare.Change
		fault  error
		want   error
	}{
		{"no grant", ruleGrant{action: identity.ActionUnitReadAccess, object: obj}, good, nil, identity.ErrDenied},
		{
			"a grant on another producer",
			ruleGrant{action: identity.ActionUnitManageSharing, object: obj.WithUnitID("ws-2")},
			good, nil, identity.ErrDenied,
		},
		{
			"another producer", new(denyAuthorizer),
			with(func(c *outputshare.Change) { c.Producer = obj.WithUnitID("ws-2") }), nil, outputshare.ErrNotFound,
		},
		{"a bad ID", manage, with(func(c *outputshare.Change) { c.ID = "../x" }), nil, outputshare.ErrInvalid},
		{"an old version", manage, with(func(c *outputshare.Change) { c.Version = 2 }), nil, outputshare.ErrConflict},
		{
			"nothing shared", manage,
			with(func(c *outputshare.Change) { c.Shares = outputshare.Selection{} }), nil, outputshare.ErrInvalid,
		},
		{"a stale fence", manage, good, namespace.ErrFenced, namespace.ErrFenced},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			store := new(ruleStore)
			store.rule, store.writeErr = saved, tt.fault

			got, err := ruleService(t, store, tt.auth).Replace(t.Context(), alice(), tt.change, hostileEntry())
			if !errors.Is(err, tt.want) || got.ID != "" {
				t.Fatalf("Replace = %+v, %v, want %v", got, err, tt.want)
			}

			if !reflect.DeepEqual(store.rule, saved) || len(store.entries) != 0 {
				t.Fatalf("a refused change wrote %+v and %d entries", store.rule, len(store.entries))
			}
		})
	}
}

// anyVersion is a store that changes a rule at each version.
type anyVersion struct{ *ruleStore }

func (s anyVersion) Replace(
	ctx context.Context, c outputshare.Change, fence namespace.Fence, e audit.Entry,
) (outputshare.Rule, error) {
	c.Version = s.rule.Version

	return s.ruleStore.Replace(ctx, c, fence, e)
}

// TestReplaceRuleChecksTheVersion proves the check of the service alone. Without
// it, an entry could hold lists that the caller did not read.
func TestReplaceRuleChecksTheVersion(t *testing.T) {
	t.Parallel()

	store := new(ruleStore)
	svc := ruleService(t, anyVersion{store}, new(denyAuthorizer))

	rule, err := svc.Save(t.Context(), alice(), newRule(producerAcme().Unit, namespaceConsumer()), hostileEntry())
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	c := outputshare.Change{
		Producer: rule.Producer,
		ID:       rule.ID,
		Version:  9,
		Shares:   onlyNamed(t, []string{"vpc"}, nil),
	}
	if _, err = svc.Replace(t.Context(), alice(), c, hostileEntry()); !errors.Is(err, outputshare.ErrConflict) {
		t.Fatalf("Replace = %v, want ErrConflict", err)
	}

	if len(store.entries) != 1 {
		t.Errorf("%d entries, want only the save", len(store.entries))
	}
}

// TestGetRuleNeedsReadAccess proves that a read of one rule needs the read of
// the access of its producer.
func TestGetRuleNeedsReadAccess(t *testing.T) {
	t.Parallel()

	obj := producerAcme().Unit
	store := new(ruleStore)
	store.rule.ID, store.rule.Producer = "osr-1", obj

	read := ruleService(t, store, ruleGrant{action: identity.ActionUnitReadAccess, object: obj})
	if got, err := read.Get(t.Context(), alice(), obj, "osr-1"); err != nil || got.ID != "osr-1" {
		t.Fatalf("Get = %+v, %v", got, err)
	}

	manage := ruleService(t, store, ruleGrant{action: identity.ActionUnitManageSharing, object: obj})
	if got, err := manage.Get(t.Context(), alice(), obj, "osr-1"); !errors.Is(err, identity.ErrDenied) || got.ID != "" {
		t.Fatalf("Get without the action = %+v, %v, want ErrDenied", got, err)
	}
}

var errStateRead = errors.New("the state is not readable")

// allNames returns the text of the states when each of the three names has the
// same one.
func allNames(state outputsharesvc.OutputState) string {
	return strings.Join([]string{string(state), string(state), string(state)}, ", ")
}

// TestOutputStates proves what a caller learns about the names of a rule.
func TestOutputStates(t *testing.T) {
	t.Parallel()

	obj := producerAcme().Unit
	read := ruleGrant{action: identity.ActionUnitReadOutputs, object: obj}
	job := alice()
	job.JobID = "job-1"

	for _, tt := range []struct {
		name       string
		auth       outputsharesvc.Authorizer
		caller     identity.Principal
		producer   identity.Object
		state      outputshare.State
		stateErr   error
		want       string
		wantReads  int
		wantFailed bool
	}{
		{"a reader", read, alice(), obj, outputshare.State{ID: latestID, ClientEncrypted: false}, nil, "plain, secret, not-found", 1, false},
		{
			"no unit:read-outputs",
			ruleGrant{action: identity.ActionUnitManageSharing, object: obj},
			alice(), obj,
			outputshare.State{ID: "", ClientEncrypted: false},
			nil, allNames(outputsharesvc.OutputUnknown), 0, false,
		},
		{"a job", read, job, obj, outputshare.State{ID: latestID, ClientEncrypted: false}, nil, allNames(outputsharesvc.OutputUnknown), 0, false},
		{
			"a namespace", read, alice(), identity.NamespaceObject("acme"),
			outputshare.State{ID: latestID, ClientEncrypted: false},
			nil, allNames(outputsharesvc.OutputUnknown), 0, false,
		},
		{"no state", read, alice(), obj, outputshare.State{ID: "", ClientEncrypted: false}, nil, allNames(outputsharesvc.OutputNotFound), 0, false},
		{
			"a state that the client encrypted", read, alice(), obj,
			outputshare.State{ID: latestID, ClientEncrypted: true},
			nil, allNames(outputsharesvc.OutputUnknown), 0, true,
		},
		{
			"a failed read", read, alice(), obj,
			outputshare.State{ID: "", ClientEncrypted: false},
			errStateRead, allNames(outputsharesvc.OutputUnknown), 0, true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reader, rig, source := newReaderRig(t)
			rig.states.state, rig.states.err = tt.state, tt.stateErr
			source.outputs = []outputshare.Output{
				{
					Name:        "a",
					Secret:      false,
					Value:       json.RawMessage(`1`),
					HoldsSecret: false,
				},
				{Name: "b", Secret: true, Value: nil, HoldsSecret: false},
			}

			states, err := ruleService(
				t,
				new(ruleStore),
				tt.auth,
			).OutputStates(t.Context(), tt.caller, reader, tt.producer)
			got := string(states.Of("a") + ", " + states.Of("b") + ", " + states.Of("c"))

			if got != tt.want || (err != nil) != tt.wantFailed || source.reads != tt.wantReads {
				t.Errorf(
					"states = %q, %v, %d reads, want %q and %d reads",
					got,
					err,
					source.reads,
					tt.want,
					tt.wantReads,
				)
			}

			if len(rig.audit.entries) != 0 {
				t.Errorf("the read of the states wrote %+v", rig.audit.entries)
			}
		})
	}
}
