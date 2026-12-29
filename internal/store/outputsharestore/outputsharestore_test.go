package outputsharestore_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/outputsharestore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

func TestRemovedChangeListsEachRule(t *testing.T) {
	t.Parallel()

	if _, ok := outputsharestore.RemovedChange(nil); ok {
		t.Fatal("RemovedChange(nil) reports a change, want none: no rule was removed")
	}

	c, ok := outputsharestore.RemovedChange([]string{"acme/rule-001", "globex/rule-002"})
	if !ok || c.Key != outputsharestore.RemovedKey || c.Old == nil || *c.Old != "acme/rule-001\nglobex/rule-002" {
		t.Fatalf("RemovedChange = %+v, %v, want the key and the two rules", c, ok)
	}
}

func TestRemovedChangeIsBounded(t *testing.T) {
	t.Parallel()

	const total = 5000

	removed := make([]string, total)
	for i := range removed {
		removed[i] = fmt.Sprintf("acme/rule-%05d", i)
	}

	c, ok := outputsharestore.RemovedChange(removed)
	if !ok || c.Old == nil {
		t.Fatal("RemovedChange reports no change for 5000 rules")
	}

	if len(*c.Old) > audit.MaxChangeValueLen {
		t.Fatalf("the change holds %d bytes, want at most %d", len(*c.Old), audit.MaxChangeValueLen)
	}

	if !strings.HasSuffix(*c.Old, "\n(4000 more)") {
		t.Fatalf(
			"the change does not end with the count of the rules that it leaves out: %q",
			(*c.Old)[len(*c.Old)-20:],
		)
	}
}

// TestCheckPutRefusesHostileConsumers sends each hostile consumer to the store
// check alone, as if the service and the handler had passed it. The same rule
// with a good ID passes, so the refusal comes from the consumer ID.
func TestCheckPutRefusesHostileConsumers(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "a")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}
	var entry audit.Entry
	entry.At = time.UnixMilli(1_700_000_000_000)

	rule := func(id string) outputshare.Rule {
		return outputshare.Rule{
			CreatedAt: time.Time{}, ID: "rule-001", CreatedBy: "tester", Producer: unit.WithUnitID("ws-a"),
			Consumer: outputshare.Consumer{Kind: outputshare.ConsumerUnit, Namespace: "acme", ID: id},
			Shares:   outputshare.AllPlain(), Version: 1,
		}
	}

	if _, err = outputsharestore.CheckPut(rule("ws-ok"), fence, entry); err != nil {
		t.Fatalf("CheckPut with a good consumer ID = %v, want nil", err)
	}

	for _, id := range []string{
		"", "A", "a/b", "a b", "a\nb", "../x", "a.b", strings.Repeat("a", outputshare.MaxIDBytes+1),
	} {
		if _, err = outputsharestore.CheckPut(rule(id), fence, entry); !errors.Is(err, outputshare.ErrInvalid) {
			t.Fatalf("CheckPut with the consumer ID %q = %v, want ErrInvalid", id, err)
		}
	}
}

// lookupSpy is a Lookup that finds each object and records each call.
type lookupSpy struct {
	calls []string
}

func (l *lookupSpy) UnitExists(_ context.Context, ns namespace.Name, id string) (bool, error) {
	l.calls = append(l.calls, "unit-exists "+ns.String()+"/"+id)
	return true, nil
}

func (l *lookupSpy) CollectionExists(_ context.Context, ns namespace.Name, id string) (bool, error) {
	l.calls = append(l.calls, "collection-exists "+ns.String()+"/"+id)
	return true, nil
}

func (l *lookupSpy) UnitID(_ context.Context, ns namespace.Name, tool, name string) (string, bool, error) {
	l.calls = append(l.calls, "unit-id "+ns.String()+"/"+tool+"/"+name)
	return "ws-a", true, nil
}

func (l *lookupSpy) CollectionID(_ context.Context, ns namespace.Name, key string) (string, bool, error) {
	l.calls = append(l.calls, "collection-id "+ns.String()+"/"+key)
	return "col-a", true, nil
}

func (l *lookupSpy) Count(_ context.Context, _ outputsharestore.Key) (int64, error) {
	l.calls = append(l.calls, "count")
	return 0, nil
}

func (l *lookupSpy) Insert(_ context.Context, _ outputsharestore.Insert) (int64, error) {
	l.calls = append(l.calls, "insert")
	return 1, nil
}

func (l *lookupSpy) InsertOutput(_ context.Context, _ outputsharestore.Output) error {
	l.calls = append(l.calls, "insert-output")
	return nil
}

// TestPutRefusesAConsumerOfAnotherNamespace sends a rule with a consumer of
// another namespace straight to Put, as if CheckPut, the service and the
// handler had passed it. Put must refuse it before it looks up the consumer.
func TestPutRefusesAConsumerOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "a")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	for _, c := range []outputshare.Consumer{
		{Kind: outputshare.ConsumerNamespace, Namespace: "beta", ID: ""},
		{Kind: outputshare.ConsumerUnit, Namespace: "beta", ID: "ws-b"},
		{Kind: outputshare.ConsumerCollection, Namespace: "beta", ID: "col-b"},
	} {
		rule := outputshare.Rule{
			CreatedAt: time.Time{}, ID: "rule-001", CreatedBy: "tester", Producer: unit.WithUnitID("ws-a"), Consumer: c,
			Shares: outputshare.AllPlain(), Version: 1,
		}
		row := outputsharestore.Insert{
			Namespace:         "acme",
			ID:                "rule-001",
			ProducerKind:      "unit",
			ProducerID:        "ws-a",
			ConsumerKind:      string(c.Kind),
			ConsumerNamespace: c.Namespace.String(),
			ConsumerID:        c.ID,
			CreatedBy:         "tester",
			CreatedAtMs:       1_700_000_000_000,
			SharesEachPlain:   1,
		}
		spy := new(lookupSpy)
		if err := outputsharestore.Put(t.Context(), spy, rule, row); !errors.Is(err, outputshare.ErrInvalid) {
			t.Fatalf("Put with the consumer %s = %v, want ErrInvalid", c, err)
		}

		for _, call := range spy.calls {
			if strings.Contains(call, "beta") || call == "insert" || call == "count" {
				t.Fatalf("Put with the consumer %s called %q", c, call)
			}
		}
	}
}

// TestFindArgsDropsTheNamespaceForAnotherNamespace sends a consumer of
// another namespace straight to FindArgs, as if the SQL filter and the
// callers did not exist. The namespace argument must be empty, so that the
// cover query matches no rule.
func TestFindArgsDropsTheNamespaceForAnotherNamespace(t *testing.T) {
	t.Parallel()

	producerUnit, err := identity.UnitObject("opentofu", "acme", "a")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	consumerUnit, err := identity.UnitObject("opentofu", "beta", "b")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	producer := outputshare.Placement{Unit: producerUnit.WithUnitID("ws-a"), Collection: identity.Object{}}
	same := outputshare.Placement{Unit: producerUnit.WithUnitID("ws-c"), Collection: identity.Object{}}
	other := outputshare.Placement{Unit: consumerUnit.WithUnitID("ws-b"), Collection: identity.Object{}}

	args, ns, err := outputsharestore.FindArgs(producer, same)
	if err != nil || args.Namespace != "acme" || ns != "acme" {
		t.Fatalf("FindArgs in one namespace = %+v %q %v, want the namespace acme", args, ns, err)
	}

	args, _, err = outputsharestore.FindArgs(producer, other)
	if err != nil || args.Namespace != "" {
		t.Fatalf("FindArgs for another namespace = %+v %v, want an empty namespace argument", args, err)
	}
}

// TestRowRefusesHostileSelections sends a stored row straight to Row.Rule, as if
// the constraints of the tables did not exist. Each damaged selection and version
// gives ErrInvalid, so the row matches nothing.
func TestRowRefusesHostileSelections(t *testing.T) {
	t.Parallel()

	row := func(each, version int64, outputs string) outputsharestore.Row {
		return outputsharestore.Row{
			ID: "rule-1", ProducerKind: "namespace", ProducerID: "", ConsumerKind: "namespace",
			ConsumerNamespace: "acme", ConsumerID: "", CreatedBy: "tester", CreatedAtMs: 1,
			SharesEachPlain: each, Version: version, Outputs: outputs,
			ProducerUnitTool: "", ProducerUnitName: "", ProducerCollectionName: "",
		}
	}

	for name, bad := range map[string]outputsharestore.Row{
		"version 0":                     row(1, 0, ""),
		"no output":                     row(0, 1, ""),
		"another value of the column":   row(2, 1, "p61"),
		"a plain name with each plain":  row(1, 1, "p61"),
		"an unknown mark":               row(0, 1, "x61"),
		"no mark":                       row(0, 1, "p61,"),
		"not hexadecimal":               row(0, 1, "pzz"),
		"an empty name":                 row(0, 1, "p"),
		"a name that is not UTF-8":      row(0, 1, "pff"),
		"a name with a hidden rune":     row(0, 1, "pe2808b"),
		"a name in both lists":          row(0, 1, "p61,s61"),
		"a name two times in one list":  row(0, 1, "s61,s61"),
		"a text that is not of a store": row(1, 1, "\x00"),
	} {
		if got, err := bad.Rule("acme"); !errors.Is(err, outputshare.ErrInvalid) {
			t.Errorf("%s = %+v, %v, want ErrInvalid", name, got, err)
		}
	}

	good, err := row(0, 3, "p61,s62,p2c").Rule("acme")
	if err != nil || good.Version != 3 || !slices.Equal(good.Shares.Plain(), []string{",", "a"}) ||
		!slices.Equal(good.Shares.Secret(), []string{"b"}) {
		t.Errorf("a good row = %+v, %v", good, err)
	}
}
