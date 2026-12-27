package changeordersvc_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// wantDenials fails the test unless the service wrote exactly the denials
// want, in order.
func wantDenials(t *testing.T, e *env, want ...denial) {
	t.Helper()

	got := e.denials.list()
	if len(got) != len(want) {
		t.Fatalf("denials = %+v, want %+v", got, want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Errorf("denial %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// wantNoWrite fails the test when the store saw a write.
func wantNoWrite(t *testing.T, e *env, before int) {
	t.Helper()

	if got := e.store.writeCount(); got != before {
		t.Errorf("store writes = %d, want %d: a refused call must not write", got, before)
	}
}

// TestServiceHostile sends hostile calls to the service as if the HTTP
// handler did not check them. Each refusal writes exactly one denial entry,
// and the store sees no write.
func TestServiceHostile(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "author refused on the last of 100 units", run: hostileAuthorRefusedOnTheLastOf100Units},
		{name: "read refused on the last of 100 units", run: hostileReadRefusedOnTheLastOf100Units},
		{
			name: "unreadable, unknown and foreign units answer alike",
			run:  hostileUnreadableUnknownAndForeignUnitsAnswerAlike,
		},
		{name: "each unit readable and author missing on one", run: hostileEachUnitReadableAndAuthorMissingOnOne},
		{name: "close by the author with no author action on one unit", run: hostileCloseWithNoAuthorActionOnOneUnit},
		{name: "agent create", run: hostileAgentCreate},
		{name: "agent record with a person request", run: hostileAgentRecordWithAPersonRequest},
		{name: "agent close", run: hostileAgentClose},
		{name: "principal with no record", run: hostilePrincipalWithNoRecord},
		{name: "same subject as the author and another ID", run: hostileSameSubjectAsTheAuthorAndAnotherID},
		{name: "principal record of another subject", run: hostilePrincipalRecordOfAnotherSubject},
		{name: "close by a person who is not an author", run: hostileCloseByAPersonWhoIsNotAnAuthor},
		{name: "get and close with one unreadable unit", run: hostileGetAndCloseWithOneUnreadableUnit},
		{name: "get of a change order of another namespace", run: hostileGetOfAChangeOrderOfAnotherNamespace},
		{name: "namespace that the caller cannot read", run: hostileNamespaceThatTheCallerCannotRead},
		{
			name: "list leaves out a change order with one unreadable unit",
			run:  hostileListLeavesOutAChangeOrderWithOneUnreadableUnit,
		},
		{name: "list with a unit filter on an unreadable unit", run: hostileListWithAUnitFilterOnAnUnreadableUnit},
		{name: "authorizer error fails closed", run: hostileAuthorizerErrorFailsClosed},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

// hostileAuthorRefusedOnTheLastOf100Units is the case "author refused on the last of 100 units" of TestServiceHostile.
func hostileAuthorRefusedOnTheLastOf100Units(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	units := allUnitIDs()
	last := unitObject(t, "ws-99", "net-99")

	e.authz.grant("carol", identity.ActionNamespaceRead, identity.NamespaceObject("acme"))
	e.authz.grant("carol", identity.ActionChangeOrderRead, identity.NamespaceObject("acme"))

	for i := range 99 {
		e.authz.grant("carol", identity.ActionChangeOrderAuthor,
			unitObject(t, units[i], strings.Replace(units[i], "ws", "net", 1)))
	}

	e.people.set("carol", "prn-carol", principal.KindPerson)

	_, err := e.svc.Create(t.Context(), person("carol"), "acme", changeordersvc.CreateInput{
		Title: "t", Description: "", Units: units,
	})
	if !errors.Is(err, identity.ErrDenied) || !strings.Contains(err.Error(), "changeorder:author") {
		t.Fatalf("Create = %v, want a denial of changeorder:author", err)
	}

	wantDenials(t, e, denial{subject: "carol", action: identity.ActionChangeOrderAuthor, object: last.String()})
	wantNoWrite(t, e, 0)
}

// hostileReadRefusedOnTheLastOf100Units is the case "read refused on the last of 100 units" of TestServiceHostile.
func hostileReadRefusedOnTheLastOf100Units(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	last := unitObject(t, "ws-99", "net-99")

	e.authz.revoke("alice", identity.ActionChangeOrderRead, identity.NamespaceObject("acme"))

	for i := range 99 {
		e.authz.grant("alice", identity.ActionChangeOrderRead, unitObject(t, allUnitIDs()[i],
			strings.Replace(allUnitIDs()[i], "ws", "net", 1)))
	}

	_, err := e.svc.Create(t.Context(), person("alice"), "acme", changeordersvc.CreateInput{
		Title: "t", Description: "", Units: allUnitIDs(),
	})
	if !errors.Is(err, changeorder.ErrInvalid) || !strings.Contains(err.Error(), "units[99]") {
		t.Fatalf("Create = %v, want ErrInvalid for units[99]", err)
	}

	wantDenials(t, e, denial{subject: "alice", action: identity.ActionChangeOrderRead, object: last.String()})
	wantNoWrite(t, e, 0)
}

// hostileUnreadableUnknownAndForeignUnitsAnswerAlike is the case "unreadable, unknown and foreign units answer alike"
// of TestServiceHostile.
func hostileUnreadableUnknownAndForeignUnitsAnswerAlike(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	ws1 := unitObject(t, "ws-1", "net-1")

	e.authz.revoke("alice", identity.ActionChangeOrderRead, identity.NamespaceObject("acme"))
	e.authz.grant("alice", identity.ActionChangeOrderRead, unitObject(t, "ws-0", "net-0"))

	msgs := map[string]string{}

	for name, second := range map[string]string{"unreadable": "ws-1", "unknown": "ws-404", "foreign": "ws-x"} {
		_, err := e.svc.Create(t.Context(), person("alice"), "acme", changeordersvc.CreateInput{
			Title: "t", Description: "", Units: []string{"ws-0", second},
		})
		if !errors.Is(err, changeorder.ErrInvalid) {
			t.Fatalf("%s: Create = %v, want ErrInvalid", name, err)
		}

		msgs[name] = err.Error()
	}

	if msgs["unreadable"] != msgs["unknown"] || msgs["unknown"] != msgs["foreign"] {
		t.Errorf("the messages differ: %q", msgs)
	}

	if !strings.Contains(msgs["unknown"], "units[1]") {
		t.Errorf("message %q does not name units[1]", msgs["unknown"])
	}

	// The unknown and the foreign unit name no unit of acme: only the
	// unreadable unit writes an entry, with the unit as its object.
	wantDenials(t, e, denial{subject: "alice", action: identity.ActionChangeOrderRead, object: ws1.String()})
	wantNoWrite(t, e, 0)
}

// hostileEachUnitReadableAndAuthorMissingOnOne is the case "each unit readable and author missing on one" of
// TestServiceHostile.
func hostileEachUnitReadableAndAuthorMissingOnOne(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	ws1 := unitObject(t, "ws-1", "net-1")

	e.authz.revoke("alice", identity.ActionChangeOrderAuthor, identity.NamespaceObject("acme"))
	e.authz.grant("alice", identity.ActionChangeOrderAuthor, unitObject(t, "ws-0", "net-0"))

	_, err := e.svc.Create(t.Context(), person("alice"), "acme", changeordersvc.CreateInput{
		Title: "t", Description: "", Units: []string{"ws-0", "ws-1"},
	})

	var denied *identity.DeniedError
	if !errors.As(err, &denied) || denied.Action != identity.ActionChangeOrderAuthor {
		t.Fatalf("Create = %v, want a DeniedError of changeorder:author", err)
	}

	wantDenials(t, e, denial{subject: "alice", action: identity.ActionChangeOrderAuthor, object: ws1.String()})
	wantNoWrite(t, e, 0)
}

// hostileCloseWithNoAuthorActionOnOneUnit is the case "close by the author
// with no author action on one unit" of TestServiceHostile. The creator can
// read each unit, but lost changeorder:author on one of them.
func hostileCloseWithNoAuthorActionOnOneUnit(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	o := e.create(t, "ws-0", "ws-1")
	ws1 := unitObject(t, "ws-1", "net-1")
	writes := e.store.writeCount()

	e.authz.revoke("alice", identity.ActionChangeOrderAuthor, identity.NamespaceObject("acme"))
	e.authz.grant("alice", identity.ActionChangeOrderAuthor, unitObject(t, "ws-0", "net-0"))

	_, err := e.svc.Close(t.Context(), person("alice"), "acme", o.ID(), closeInput("done", o.Version()))

	var denied *identity.DeniedError
	if !errors.As(err, &denied) || denied.Action != identity.ActionChangeOrderAuthor {
		t.Fatalf("Close = %v, want a DeniedError of changeorder:author", err)
	}

	wantDenials(t, e, denial{subject: "alice", action: identity.ActionChangeOrderAuthor, object: ws1.String()})
	wantNoWrite(t, e, writes)
}

// hostileAgentCreate is the case "agent create" of TestServiceHostile.
func hostileAgentCreate(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	p := person("alice")
	p.Kind = identity.KindAgent

	_, err := e.svc.Create(t.Context(), p, "acme", changeordersvc.CreateInput{
		Title: "t", Description: "", Units: []string{"ws-0"},
	})
	if !errors.Is(err, changeorder.ErrAgentDenied) {
		t.Fatalf("Create = %v, want ErrAgentDenied", err)
	}

	wantDenials(t, e, denial{subject: "alice", action: identity.ActionChangeOrderAuthor, object: "acme"})
	wantNoWrite(t, e, 0)
}

// hostileAgentRecordWithAPersonRequest is the case "agent record with a person request" of TestServiceHostile.
func hostileAgentRecordWithAPersonRequest(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	e.people.set("alice", "prn-alice", principal.KindAgent)

	_, err := e.svc.Create(t.Context(), person("alice"), "acme", changeordersvc.CreateInput{
		Title: "t", Description: "", Units: []string{"ws-0"},
	})
	if !errors.Is(err, changeorder.ErrAgentDenied) {
		t.Fatalf("Create = %v, want ErrAgentDenied", err)
	}

	wantDenials(t, e, denial{subject: "alice", action: identity.ActionChangeOrderAuthor, object: "acme"})
	wantNoWrite(t, e, 0)
}

// hostileAgentClose is the case "agent close" of TestServiceHostile.
func hostileAgentClose(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	o := e.create(t, "ws-0")
	p := person("alice")
	p.Kind = identity.KindAgent

	_, err := e.svc.Close(t.Context(), p, "acme", o.ID(), closeInput("done", o.Version()))
	if !errors.Is(err, changeorder.ErrAgentDenied) {
		t.Fatalf("Close = %v, want ErrAgentDenied", err)
	}

	wantDenials(t, e, denial{subject: "alice", action: identity.ActionChangeOrderAuthor, object: "acme"})
	wantNoWrite(t, e, 1)
}

// hostilePrincipalWithNoRecord is the case "principal with no record" of TestServiceHostile.
func hostilePrincipalWithNoRecord(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	o := e.create(t, "ws-0")

	for _, a := range []identity.Action{
		identity.ActionNamespaceRead, identity.ActionChangeOrderRead, identity.ActionChangeOrderAuthor,
	} {
		e.authz.grant("ghost", a, identity.NamespaceObject("acme"))
	}

	_, err := e.svc.Create(t.Context(), person("ghost"), "acme", changeordersvc.CreateInput{
		Title: "t", Description: "", Units: []string{"ws-0"},
	})
	if !errors.Is(err, changeorder.ErrInvalid) {
		t.Fatalf("Create = %v, want ErrInvalid", err)
	}

	_, err = e.svc.Close(t.Context(), person("ghost"), "acme", o.ID(), closeInput("done", o.Version()))
	if !errors.Is(err, changeorder.ErrNotAuthor) {
		t.Fatalf("Close = %v, want ErrNotAuthor", err)
	}

	wantDenials(t, e,
		denial{subject: "ghost", action: identity.ActionChangeOrderAuthor, object: "acme"},
		denial{subject: "ghost", action: identity.ActionChangeOrderAuthor, object: "acme"},
	)
	wantNoWrite(t, e, 1)
}

// hostileSameSubjectAsTheAuthorAndAnotherID is the case "same subject as the author and another ID" of
// TestServiceHostile.
func hostileSameSubjectAsTheAuthorAndAnotherID(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	o := e.create(t, "ws-0")

	e.people.set("alice", "prn-alice-again", principal.KindPerson)

	_, err := e.svc.Close(t.Context(), person("alice"), "acme", o.ID(), closeInput("done", o.Version()))
	if !errors.Is(err, changeorder.ErrNotAuthor) {
		t.Fatalf("Close = %v, want ErrNotAuthor", err)
	}

	wantDenials(t, e, denial{subject: "alice", action: identity.ActionChangeOrderAuthor, object: "acme"})
	wantNoWrite(t, e, 1)
}

// hostilePrincipalRecordOfAnotherSubject is a store that answers the
// record of alice for the subject mallory. The service refuses to act for
// mallory with it.
func hostilePrincipalRecordOfAnotherSubject(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	o := e.create(t, "ws-0")

	e.people.mu.Lock()
	e.people.recs["mallory"] = e.people.recs["alice"]
	e.people.mu.Unlock()

	for _, a := range []identity.Action{
		identity.ActionNamespaceRead, identity.ActionChangeOrderRead, identity.ActionChangeOrderAuthor,
	} {
		e.authz.grant("mallory", a, identity.NamespaceObject("acme"))
	}

	_, err := e.svc.Close(t.Context(), person("mallory"), "acme", o.ID(), closeInput("done", o.Version()))
	if !errors.Is(err, changeorder.ErrNotAuthor) {
		t.Fatalf("Close = %v, want ErrNotAuthor", err)
	}

	wantDenials(t, e, denial{subject: "mallory", action: identity.ActionChangeOrderAuthor, object: "acme"})
	wantNoWrite(t, e, 1)
}

// hostileCloseByAPersonWhoIsNotAnAuthor is the case "close by a person who is not an author" of TestServiceHostile.
func hostileCloseByAPersonWhoIsNotAnAuthor(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	o := e.create(t, "ws-0")

	_, err := e.svc.Close(t.Context(), person("bob"), "acme", o.ID(), closeInput("done", o.Version()))
	if !errors.Is(err, changeorder.ErrNotAuthor) {
		t.Fatalf("Close = %v, want ErrNotAuthor", err)
	}

	wantDenials(t, e, denial{subject: "bob", action: identity.ActionChangeOrderAuthor, object: "acme"})
	wantNoWrite(t, e, 1)
}

// hostileGetAndCloseWithOneUnreadableUnit is the case "get and close with one unreadable unit" of TestServiceHostile.
func hostileGetAndCloseWithOneUnreadableUnit(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	o := e.create(t, "ws-0", "ws-1")
	ws1 := unitObject(t, "ws-1", "net-1")

	e.authz.revoke("bob", identity.ActionChangeOrderRead, identity.NamespaceObject("acme"))
	e.authz.grant("bob", identity.ActionChangeOrderRead, unitObject(t, "ws-0", "net-0"))

	if _, err := e.svc.Get(t.Context(), person("bob"), "acme", o.ID()); !errors.Is(err, changeorder.ErrNotFound) {
		t.Fatalf("Get = %v, want ErrNotFound", err)
	}

	_, err := e.svc.Close(t.Context(), person("bob"), "acme", o.ID(), closeInput("done", o.Version()))
	if !errors.Is(err, changeorder.ErrNotFound) {
		t.Fatalf("Close = %v, want ErrNotFound", err)
	}

	_, unknownErr := e.svc.Get(t.Context(), person("bob"), "acme", changeorder.NewID())
	if !errors.Is(unknownErr, changeorder.ErrNotFound) {
		t.Fatalf("Get of an unknown ID = %v, want ErrNotFound", unknownErr)
	}

	wantDenials(t, e,
		denial{subject: "bob", action: identity.ActionChangeOrderRead, object: ws1.String()},
		denial{subject: "bob", action: identity.ActionChangeOrderRead, object: ws1.String()},
	)
	wantNoWrite(t, e, 1)
}

// hostileGetOfAChangeOrderOfAnotherNamespace is the case "get of a change order of another namespace" of
// TestServiceHostile.
func hostileGetOfAChangeOrderOfAnotherNamespace(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	o := e.create(t, "ws-0")

	if _, err := e.svc.Get(t.Context(), person("alice"), "other", o.ID()); !errors.Is(err, changeorder.ErrNotFound) {
		t.Fatalf("Get = %v, want ErrNotFound", err)
	}

	for _, id := range []changeorder.ID{"cho-../x", changeorder.ID(strings.Repeat("a", 300)), "cho-\x00"} {
		if _, err := e.svc.Get(t.Context(), person("alice"), "acme", id); !errors.Is(err, changeorder.ErrNotFound) {
			t.Errorf("Get(%q) = %v, want ErrNotFound", id, err)
		}
	}
}

// hostileNamespaceThatTheCallerCannotRead is the case "namespace that the caller cannot read" of TestServiceHostile.
func hostileNamespaceThatTheCallerCannotRead(t *testing.T) {
	t.Helper()

	e := newEnv(t)

	_, err := e.svc.Create(t.Context(), person("bob"), "other", changeordersvc.CreateInput{
		Title: "t", Description: "", Units: []string{"ws-x"},
	})
	if !errors.Is(err, namespace.ErrNotFound) {
		t.Fatalf("Create = %v, want namespace.ErrNotFound", err)
	}

	wantDenials(t, e, denial{subject: "bob", action: identity.ActionNamespaceRead, object: "other"})
	wantNoWrite(t, e, 0)
}

// hostileListLeavesOutAChangeOrderWithOneUnreadableUnit is the case "list leaves out a change order with one unreadable
// unit" of TestServiceHostile.
func hostileListLeavesOutAChangeOrderWithOneUnreadableUnit(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	readable := e.create(t, "ws-0")
	e.create(t, "ws-0", "ws-1")

	e.authz.revoke("bob", identity.ActionChangeOrderRead, identity.NamespaceObject("acme"))
	e.authz.grant("bob", identity.ActionChangeOrderRead, unitObject(t, "ws-0", "net-0"))

	res, err := e.svc.List(t.Context(), person("bob"), filter(""))
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	if len(res.Orders) != 1 || res.Orders[0].ID() != readable.ID() || res.LeftOut != 1 {
		t.Fatalf("List = %d orders, leftOut %d, want 1 order and leftOut 1", len(res.Orders), res.LeftOut)
	}
}

// hostileListWithAUnitFilterOnAnUnreadableUnit is the case "list with a unit filter on an unreadable unit" of
// TestServiceHostile.
func hostileListWithAUnitFilterOnAnUnreadableUnit(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	e.create(t, "ws-0", "ws-1")
	e.create(t, "ws-1")
	ws1 := unitObject(t, "ws-1", "net-1")

	e.authz.revoke("bob", identity.ActionChangeOrderRead, identity.NamespaceObject("acme"))
	e.authz.grant("bob", identity.ActionChangeOrderRead, unitObject(t, "ws-0", "net-0"))

	res, err := e.svc.List(t.Context(), person("bob"), filter("ws-1"))
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	if len(res.Orders) != 0 || res.LeftOut != 0 || res.NextPageToken != "" {
		t.Fatalf("List = %d orders, leftOut %d, token %q, want none", len(res.Orders), res.LeftOut,
			res.NextPageToken)
	}

	wantDenials(t, e, denial{subject: "bob", action: identity.ActionChangeOrderRead, object: ws1.String()})
}

// hostileAuthorizerErrorFailsClosed is the case "authorizer error fails closed" of TestServiceHostile.
func hostileAuthorizerErrorFailsClosed(t *testing.T) {
	t.Helper()

	e := newEnv(t)
	o := e.create(t, "ws-0")
	e.authz.fail = identity.ActionChangeOrderRead

	if _, err := e.svc.Get(t.Context(), person("alice"), "acme", o.ID()); err == nil {
		t.Fatal("Get passed with a failed authorizer")
	}

	if _, err := e.svc.List(t.Context(), person("alice"), filter("ws-0")); err == nil {
		t.Fatal("List passed with a failed authorizer")
	}

	_, err := e.svc.Create(t.Context(), person("alice"), "acme", changeordersvc.CreateInput{
		Title: "t", Description: "", Units: []string{"ws-0"},
	})
	if err == nil {
		t.Fatal("Create passed with a failed authorizer")
	}

	wantNoWrite(t, e, 1)
}

// TestFailedCheckGoesToTheDenialWriterWithItsError checks that each place that
// authorizes gives the error of a failed check to the writer, so the writer can
// name an outage. No such check writes the entry of a refusal.
func TestFailedCheckGoesToTheDenialWriterWithItsError(t *testing.T) {
	t.Parallel()

	in := changeordersvc.CreateInput{Title: "t", Description: "", Units: []string{"ws-0"}}
	create := func(e *env, _ changeorder.Order) error {
		_, err := e.svc.Create(t.Context(), person("alice"), "acme", in)

		return err
	}
	get := func(e *env, o changeorder.Order) error {
		_, err := e.svc.Get(t.Context(), person("alice"), "acme", o.ID())

		return err
	}
	list := func(e *env, _ changeorder.Order) error {
		_, err := e.svc.List(t.Context(), person("alice"), filter("ws-0"))

		return err
	}

	for _, tc := range []struct {
		name string
		fail identity.Action
		call func(e *env, o changeorder.Order) error
	}{
		{"units of a create", identity.ActionChangeOrderRead, create},
		{"author action of a create", identity.ActionChangeOrderAuthor, create},
		{"units of a read", identity.ActionChangeOrderRead, get},
		{"namespace of a read", identity.ActionNamespaceRead, get},
		{"unit filter of a list", identity.ActionChangeOrderRead, list},
	} {
		e := newEnv(t)
		o := e.create(t, "ws-0")
		e.authz.fail = tc.fail

		if err := tc.call(e, o); !errors.Is(err, errStore) {
			t.Fatalf("%s: err = %v, want the error of the authorizer", tc.name, err)
		}

		failed := e.denials.failed
		if len(failed) != 1 || failed[0].check.action != tc.fail || !errors.Is(failed[0].err, errStore) {
			t.Fatalf("%s: failed checks = %+v, want one for %s with its error", tc.name, failed, tc.fail)
		}

		wantDenials(t, e)
	}
}

// filter returns the filter of a list of acme with the unit filter unit.
func filter(unit string) changeorder.Filter {
	return changeorder.Filter{Namespace: "acme", States: nil, Unit: unit, Author: "", PageSize: 0, PageToken: ""}
}

// TestCloseChecks checks the refusals of a close that are not access
// refusals: no reason, a reason that the audit log refuses, a stale version.
func TestCloseChecks(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	o := e.create(t, "ws-0")

	cases := []struct {
		name    string
		reason  string
		version int64
		want    error
	}{
		{name: "no reason", reason: "", version: o.Version(), want: changeorder.ErrReasonRequired},
		{name: "reason with a line break", reason: "a\nb", version: o.Version(), want: changeorder.ErrInvalid},
		{
			name:    "reason with a right-to-left mark",
			reason:  "a\u200fb",
			version: o.Version(),
			want:    changeorder.ErrInvalid,
		},
		{
			name:    "reason of 501 characters",
			reason:  strings.Repeat("r", 501),
			version: o.Version(),
			want:    changeorder.ErrInvalid,
		},
		{name: "stale version", reason: "done", version: o.Version() + 1, want: changeorder.ErrConflict},
	}

	for _, tc := range cases {
		_, err := e.svc.Close(t.Context(), person("alice"), "acme", o.ID(), closeInput(tc.reason, tc.version))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: Close = %v, want %v", tc.name, err, tc.want)
		}

		// The service refuses the reason itself, before the store checks the
		// audit entry: the message names the field.
		if errors.Is(tc.want, changeorder.ErrInvalid) && (err == nil || !strings.Contains(err.Error(), "reason:")) {
			t.Errorf("%s: Close = %v, want the refusal of the reason by the service", tc.name, err)
		}
	}

	wantNoWrite(t, e, 1)
	wantDenials(t, e)
}

// changeValue returns the value of the change key of e, and false when e has
// none.
func changeValue(e audit.Entry, key string) (string, bool) {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New, true
		}
	}

	return "", false
}

// TestAuditEntries checks the entries of a create and a close,
// the order of the unit changes, and that a refused write adds no entry.
func TestAuditEntries(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	o := e.create(t, "ws-2", "ws-0", "ws-1")

	entries := e.store.auditEntries()
	if len(entries) != 1 {
		t.Fatalf("entries after a create = %d, want 1", len(entries))
	}

	checkCreateEntry(t, entries[0], o)

	// A refused close adds no entry.
	if _, err := e.svc.Close(t.Context(), person("bob"), "acme", o.ID(), closeInput("done", o.Version())); err == nil {
		t.Fatal("Close by bob passed")
	}

	if got := len(e.store.auditEntries()); got != 1 {
		t.Fatalf("entries after a refused close = %d, want 1", got)
	}

	e.now.set(t0().Add(time.Hour))

	_, err := e.svc.Close(t.Context(), person("alice"), "acme", o.ID(), closeInput("not needed", o.Version()))
	if err != nil {
		t.Fatalf("Close: %v", err)
	}

	entries = e.store.auditEntries()
	if len(entries) != 2 {
		t.Fatalf("entries after a close = %d, want 2", len(entries))
	}

	cl := entries[1]
	if cl.Reason != "not needed" || cl.Action != string(identity.ActionChangeOrderAuthor) || cl.Object != "acme" ||
		!cl.At.Equal(t0().Add(time.Hour)) || len(cl.Changes) != 2 {
		t.Errorf("close entry = %+v", cl)
	}
}

// checkCreateEntry checks the create entry c of o.
func checkCreateEntry(t *testing.T, c audit.Entry, o changeorder.Order) {
	t.Helper()

	if c.Subject != "alice" || c.Action != string(identity.ActionChangeOrderAuthor) || c.Object != "acme" ||
		c.Kind != audit.KindChange || c.Outcome != audit.OutcomeSuccess || c.ObjectID != o.ID().String() ||
		c.Namespace != "acme" || c.Reason != "" {
		t.Errorf("create entry = %+v", c)
	}

	for key, want := range map[string]string{"changeOrder": o.ID().String(), "revision": "1", "title": "Rotate keys"} {
		if got, _ := changeValue(c, key); got != want {
			t.Errorf("create change %s = %q, want %q", key, got, want)
		}
	}

	checkUnitChanges(t, c, o)
}

// checkUnitChanges checks the unit changes of the create entry c of o: one
// for each unit, in the order of the units.
func checkUnitChanges(t *testing.T, c audit.Entry, o changeorder.Order) {
	t.Helper()

	units := o.Current().Units()
	for i, wantID := range []string{"ws-2", "ws-0", "ws-1"} {
		got, ok := changeValue(c, changeordersvc.UnitKey(i))
		if !ok || got != changeordersvc.UnitValue(units[i]) || !strings.HasPrefix(got, wantID+" ") {
			t.Errorf("unit change %d = %q, want the unit %s", i, got, wantID)
		}
	}

	if sorted := audit.EncodeChanges(c.Changes); strings.Index(sorted, "ws-2") > strings.Index(sorted, "ws-0") {
		t.Errorf("the stored changes do not keep the order of the units: %s", sorted)
	}

	for _, ch := range c.Changes {
		if strings.Contains(ch.New, "Rotate the keys.") {
			t.Errorf("the create entry holds the description in %s", ch.Key)
		}
	}
}

// closeInput returns the input of a close.
func closeInput(reason string, version int64) changeordersvc.CloseInput {
	return changeordersvc.CloseInput{Reason: reason, Version: version}
}
