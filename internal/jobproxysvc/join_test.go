package jobproxysvc_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/jobproxysvc"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/rulestore"
)

// errListDown is the error of a store that cannot read the unit sets.
var errListDown = errors.New("database is down")

// tunnelDoc returns a valid document with one proxy rule of id that tunnels
// host.
func tunnelDoc(id, host string) []byte {
	return []byte(`{"rules":[{"id":"` + id + `","operations":["plan"],"host":"` + host + `","mode":"tunnel"}]}`)
}

// TestPutRefusesASetThatCannotBeJoined sends sets that the proxy session
// cannot join with the stored set of the other scope. The memory store runs no
// join check, so the refusal comes from the service alone.
func TestPutRefusesASetThatCannotBeJoined(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		stored rulestore.Scope
		saved  rulestore.Scope
		first  []byte
		second []byte
		ruleID string
	}{
		{
			name: "unit set uses the id of a namespace rule", stored: nsScope(), saved: unitScope(),
			first: doc("a", "ns.example.com"), second: doc("a", "unit.example.com"), ruleID: "a",
		},
		{
			name: "unit set gives a namespace host another mode", stored: nsScope(), saved: unitScope(),
			first: doc("a", "api.example.com"), second: tunnelDoc("b", "api.example.com"), ruleID: "b",
		},
		{
			name: "namespace set uses the id of a unit rule", stored: unitScope(), saved: nsScope(),
			first: doc("a", "unit.example.com"), second: doc("a", "ns.example.com"), ruleID: "a",
		},
		{
			name: "namespace set gives a unit host another mode", stored: unitScope(), saved: nsScope(),
			first: doc("a", "api.example.com"), second: tunnelDoc("b", "api.example.com"), ruleID: "a",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := newMemStore()
			svc := newService(t, store)
			mustPut(t, svc, tc.stored, tc.first)

			_, err := svc.Put(t.Context(), jobproxysvc.PutRequest{
				Scope: tc.saved, Document: tc.second, IfMatch: "", Entry: entryOf(),
			})

			switch {
			case !errors.Is(err, rulestore.ErrScopeConflict):
				t.Fatalf("Put = %v, want ErrScopeConflict", err)
			case !errors.Is(err, jobproxy.ErrInvalid):
				t.Fatalf("Put = %v, want it to wrap jobproxy.ErrInvalid (a 422)", err)
			case !strings.Contains(err.Error(), "proxy rule "+tc.ruleID):
				t.Fatalf("Put = %q, want it to name proxy rule %s", err.Error(), tc.ruleID)
			default:
				// The refusal names the rule.
			}

			if _, getErr := store.Get(t.Context(), tc.saved); !errors.Is(getErr, rulestore.ErrNotFound) {
				t.Fatalf("Get of the refused scope = %v, want ErrNotFound", getErr)
			}

			if n := len(store.auditEntries()); n != 1 {
				t.Fatalf("the store holds %d audit entries, want only the entry of the first save", n)
			}
		})
	}
}

// TestPutFailsClosedWhenTheUnitSetsCannotBeRead proves that a save of the
// namespace set that cannot read the unit sets stores nothing.
func TestPutFailsClosedWhenTheUnitSetsCannotBeRead(t *testing.T) {
	t.Parallel()

	store := newMemStore()
	store.failList = errListDown
	svc := newService(t, store)

	_, err := svc.Put(t.Context(), jobproxysvc.PutRequest{
		Scope: nsScope(), Document: doc("a", "ns.example.com"), IfMatch: "", Entry: entryOf(),
	})
	if !errors.Is(err, errListDown) {
		t.Fatalf("Put = %v, want the read error", err)
	}

	if n := len(store.auditEntries()); n != 0 {
		t.Fatalf("the store holds %d audit entries, want none", n)
	}
}

// TestPutRefusesAStoredSetThatDoesNotParse proves that a save fails closed
// when the stored set of the other scope is not valid.
func TestPutRefusesAStoredSetThatDoesNotParse(t *testing.T) {
	t.Parallel()

	store := newMemStore()
	store.store(nsScope(), []byte(`not json`))
	svc := newService(t, store)

	_, err := svc.Put(t.Context(), jobproxysvc.PutRequest{
		Scope: unitScope(), Document: doc("a", "unit.example.com"), IfMatch: "", Entry: entryOf(),
	})
	if !errors.Is(err, jobproxy.ErrInvalid) {
		t.Fatalf("Put = %v, want ErrInvalid", err)
	}

	if n := len(store.auditEntries()); n != 0 {
		t.Fatalf("the store holds %d audit entries, want none", n)
	}
}

// TestJoinedRefusesStoredSetsThatCannotBeJoined stores two sets that the
// proxy session cannot join, as a store that skips its check would. The
// joined and the rendered reads fail closed, and the error is not a 422 of
// the caller.
func TestJoinedRefusesStoredSetsThatCannotBeJoined(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		ns   []byte
		unit []byte
	}{
		{"one id in both scopes", doc("a", "ns.example.com"), doc("a", "unit.example.com")},
		{"one host with two modes", doc("a", "api.example.com"), tunnelDoc("b", "api.example.com")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := newMemStore()
			store.store(nsScope(), tc.ns)
			store.store(unitScope(), tc.unit)
			svc := newService(t, store)

			got, err := svc.Joined(t.Context(), nsAcme, unitWeb)
			if !errors.Is(err, jobproxysvc.ErrNotJoinable) || errors.Is(err, jobproxy.ErrInvalid) || got != nil {
				t.Fatalf("Joined = %+v, %v, want ErrNotJoinable and no ErrInvalid", got, err)
			}

			rendered, err := svc.Rendered(t.Context(), nsAcme, unitWeb, jobproxy.OperationPlan)
			if !errors.Is(err, jobproxysvc.ErrNotJoinable) || rendered != nil {
				t.Fatalf("Rendered = %+v, %v, want ErrNotJoinable", rendered, err)
			}
		})
	}
}
