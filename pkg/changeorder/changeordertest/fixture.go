// Package changeordertest holds the conformance suite of the change order
// store port. Each adapter runs RunStore with a store that has the helper
// methods of the suite.
package changeordertest

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// fixture is a store under test with the helpers that the suite needs to
// set up its cases. The store that the factory of RunStore returns must
// have these methods. Each helper fails the test on an error.
type fixture interface {
	changeorder.Store
	// MakeNamespace makes the namespace name and returns its fence.
	MakeNamespace(t *testing.T, name namespace.Name) namespace.Fence
	// BumpFence raises the failover version of the namespace name and
	// returns the new fence. Each earlier fence of name is then stale.
	BumpFence(t *testing.T, name namespace.Name) namespace.Fence
	// AddUnit adds a unit of the tool and the name to the inventory of the
	// namespace ns, and returns its reference with its stable unit ID.
	AddUnit(t *testing.T, ns namespace.Name, tool, name string) identity.Object
	// DeleteUnit marks the unit u deleted. Its inventory row stays.
	DeleteUnit(t *testing.T, u identity.Object)
	// RemakeNamespace removes the namespace name with its inventory, makes
	// it again under the same name with a new stable ID, and returns its
	// fence. It stands for a purge and a later create.
	RemakeNamespace(t *testing.T, name namespace.Name) namespace.Fence
	// DamageTitle writes a title with a newline into the stored row of id,
	// past the checks of the store.
	DamageTitle(t *testing.T, id changeorder.ID)
	// AuditEntries returns the audit entries of the namespace ns.
	AuditEntries(t *testing.T, ns namespace.Name) []audit.Entry
}

// The names of the suite.
const (
	acme namespace.Name = "acme"
	beta namespace.Name = "beta"

	toolPulumi   = "pulumi"
	toolOpenTofu = "opentofu"
)

// t0 is the time of each create of the suite.
func t0() time.Time {
	return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
}

// person returns an actor of the kind person.
func person(id, subject string) changeorder.Actor {
	return changeorder.Actor{PrincipalID: id, Subject: subject, Kind: identity.KindPerson, Agent: ""}
}

// alice is the creator of each change order of the suite.
func alice() changeorder.Actor { return person("prn-alice", "alice") }

// entry returns an audit entry of the namespace ns with the action action.
func entry(ns namespace.Name, action string) audit.Entry {
	return audit.Entry{
		At:            t0(),
		Namespace:     ns,
		Subject:       "alice",
		IDPSubject:    "",
		TokenID:       "",
		Action:        action,
		Object:        ns.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        "",
		Origin:        nil,
	}
}

// The actions of the entries of the suite.
const (
	actionCreate = "test:changeorder-create"
	actionClose  = "test:changeorder-close"
	actionExpire = "test:changeorder-expire"
)

// newOrder returns a new change order of the namespace ns with the units.
func newOrder(
	t *testing.T,
	ns namespace.Name,
	title string,
	creator changeorder.Actor,
	units ...identity.Object,
) changeorder.Order {
	t.Helper()

	o, err := changeorder.NewOrder(changeorder.Input{
		Namespace: ns, Title: title, Description: "Description of " + title, Creator: creator, Units: units,
	}, t0())
	if err != nil {
		t.Fatalf("NewOrder(%q): %v", title, err)
	}

	return o
}

// create stores o with the fence f and one create entry, and fails the test
// on an error.
func create(t *testing.T, fx fixture, o changeorder.Order, f namespace.Fence) changeorder.Order {
	t.Helper()

	got, err := fx.CreateChangeOrder(
		t.Context(),
		o,
		changeorder.Fenced{Fence: f, Entries: []audit.Entry{entry(o.Namespace(), actionCreate)}},
	)
	if err != nil {
		t.Fatalf("Create(%q): %v", o.Title(), err)
	}

	return got
}

// wantErr fails the test when err does not wrap want.
func wantErr(t *testing.T, what string, err, want error) {
	t.Helper()

	if err == nil {
		t.Fatalf("%s: error = nil, want %v", what, want)
	}

	if !errors.Is(err, want) {
		t.Fatalf("%s: error = %v, want %v", what, err, want)
	}
}

// countAction returns the count of the entries of acme with the action.
func countAction(t *testing.T, fx fixture, action string) int {
	t.Helper()

	n := 0
	entries := fx.AuditEntries(t, acme)

	for i := range entries {
		if entries[i].Action == action {
			n++
		}
	}

	return n
}

// snapshot is the observable state of a namespace: the listed change orders
// and the count of the audit entries.
type snapshot struct {
	orders  string
	entries int
}

// observe returns the snapshot of ns.
func observe(t *testing.T, fx fixture, ns namespace.Name) snapshot {
	t.Helper()

	page, err := fx.ListChangeOrders(t.Context(), changeorder.Filter{
		Namespace: ns, States: nil, Unit: "", Author: "", PageSize: changeorder.MaxPageSize, PageToken: "",
	})
	if err != nil {
		t.Fatalf("List(%q): %v", ns, err)
	}

	var b strings.Builder
	for i := range page.Orders {
		o := &page.Orders[i]
		fmt.Fprintf(&b, "%s/%s/%d;", o.ID(), o.State(), o.Version())
	}

	return snapshot{orders: b.String(), entries: len(fx.AuditEntries(t, ns))}
}

// unchanged fails the test when ns does not have the snapshot before.
func unchanged(t *testing.T, fx fixture, ns namespace.Name, before snapshot) {
	t.Helper()

	if after := observe(t, fx, ns); after != before {
		t.Fatalf("namespace %q changed after an error: %+v, want %+v", ns, after, before)
	}
}
