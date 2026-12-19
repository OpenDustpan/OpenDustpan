package changeorder_test

import (
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestNewOrderValid(t *testing.T) {
	t.Parallel()

	o := newOrder(t)

	if _, err := changeorder.ParseID(o.ID().String()); err != nil {
		t.Fatalf("ParseID(%q): %v", o.ID(), err)
	}

	if o.State() != changeorder.StatePlanning || o.Version() != 1 || o.Current().Number() != 1 {
		t.Fatalf("state %q version %d revision %d, want planning 1 1", o.State(), o.Version(), o.Current().Number())
	}

	checkNewFields(t, o)

	exp, ok := o.ExpiresAt()
	if !ok || !exp.Equal(t0().Add(changeorder.DefaultIdleTimeout)) {
		t.Fatalf("ExpiresAt() = %v %v", exp, ok)
	}
}

func checkNewFields(t *testing.T, o changeorder.Order) {
	t.Helper()

	if len(o.Current().Units()) != 2 || o.Namespace() != acme || o.Creator() != alice() {
		t.Fatalf("order = %+v", o)
	}

	if a := o.Authors(); len(a) != 1 || a[0] != alice() {
		t.Fatalf("Authors() = %v, want the creator", a)
	}

	if _, closed := o.Closure(); closed {
		t.Fatal("new order has a closure")
	}
}

// TestNewOrderHostile sends hostile input to the constructor. Each case
// gives ErrInvalid and names the bad field.
func TestNewOrderHostile(t *testing.T) {
	t.Parallel()

	other := unit(t, "beta", "net", "unit-beta")
	noID, err := identity.UnitObject("pulumi", acme, "noid")
	if err != nil {
		t.Fatal(err)
	}

	dup := units(t, 2)
	dup = append(dup, dup[0])

	agentRef := alice()
	agentRef.Agent = "dusty"

	cases := []struct {
		name    string
		ns      namespace.Name
		title   string
		desc    string
		creator changeorder.Actor
		units   []identity.Object
		mention string
	}{
		{"title of 201 characters", acme, strings.Repeat("a", 201), "", alice(), units(t, 1), "title"},
		{"empty title", acme, "", "", alice(), units(t, 1), "title"},
		{"blank title", acme, "   ", "", alice(), units(t, 1), "title"},
		{"title with a newline", acme, "a\nb", "", alice(), units(t, 1), "title"},
		{"title with a right-to-left mark", acme, "a\u202eb", "", alice(), units(t, 1), "title"},
		{"title with a NUL", acme, "a\x00b", "", alice(), units(t, 1), "title"},
		{"title not UTF-8", acme, "a\xffb", "", alice(), units(t, 1), "title"},
		{
			"description of 16 KiB plus 1", acme, "t", strings.Repeat("d", changeorder.MaxDescription+1),
			alice(), units(t, 1), "description",
		},
		{"description with a NUL", acme, "t", "a\x00", alice(), units(t, 1), "description"},
		{"no units", acme, "t", "", alice(), nil, "units"},
		{"101 units", acme, "t", "", alice(), units(t, 101), "units"},
		{"duplicate unit", acme, "t", "", alice(), dup, "units[2]"},
		{"unit of another namespace", acme, "t", "", alice(), []identity.Object{other}, "units[0]"},
		{"unit with no stable ID", acme, "t", "", alice(), []identity.Object{noID}, "units[0]"},
		{
			"unit that is a namespace",
			acme,
			"t",
			"",
			alice(),
			[]identity.Object{identity.NamespaceObject(acme)},
			"units[0]",
		},
		{"creator with no stable ID", acme, "t", "", person("", "alice"), units(t, 1), "creator"},
		{"creator with a bad stable ID", acme, "t", "", person("alice", "alice"), units(t, 1), "creator"},
		{"creator with no subject", acme, "t", "", person("prn-alice", ""), units(t, 1), "creator"},
		{
			"agent creator",
			acme,
			"t",
			"",
			changeorder.Actor{PrincipalID: "prn-dusty", Subject: "dusty", Kind: identity.KindAgent, Agent: ""},
			units(t, 1),
			"creator",
		},
		{"creator with an agent reference", acme, "t", "", agentRef, units(t, 1), "creator"},
		{
			"creator of unknown kind",
			acme,
			"t",
			"",
			changeorder.Actor{PrincipalID: "prn-x", Subject: "x", Kind: "robot", Agent: ""},
			units(t, 1),
			"creator",
		},
		{
			"bad namespace",
			"Bad Name",
			"t",
			"",
			alice(),
			[]identity.Object{unit(t, "Bad Name", "x", "unit-x")},
			"namespace",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := changeorder.NewOrder(changeorder.Input{
				Namespace: tc.ns, Title: tc.title, Description: tc.desc, Creator: tc.creator, Units: tc.units,
			}, t0())
			wantErr(t, err, changeorder.ErrInvalid, tc.mention)
		})
	}
}

func validRecord(t *testing.T) changeorder.Record {
	t.Helper()

	return changeorder.Record{
		ID:          changeorder.NewID(),
		Namespace:   acme,
		Title:       "Rotate keys",
		Description: "text",
		Creator:     alice(),
		State:       changeorder.StatePlanning,
		Version:     1,
		Revision:    1,
		Units:       units(t, 2),
		Closure:     nil,
		CreatedAt:   t0(),
		UpdatedAt:   t0(),
	}
}

func TestRestoreValid(t *testing.T) {
	t.Parallel()

	r := validRecord(t)
	r.State = changeorder.StateClosed
	r.Version = 2
	r.Closure = &changeorder.Closure{By: alice(), Reason: "Not needed.", At: t0().Add(time.Hour)}
	r.UpdatedAt = t0().Add(time.Hour)

	o, err := changeorder.Restore(r)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}

	c, closed := o.Closure()
	if !closed || c.Reason != "Not needed." || o.ID() != r.ID {
		t.Fatalf("closure = %+v %v", c, closed)
	}
}

// TestRestoreHostile sends damaged stored records to Restore. Each one gives
// ErrInvalid and no value.
func TestRestoreHostile(t *testing.T) {
	t.Parallel()

	agentKind := alice()
	agentKind.Kind = identity.KindAgent

	agentRef := alice()
	agentRef.Agent = "dusty"

	cases := []struct {
		name string
		edit func(r *changeorder.Record)
	}{
		{"bad ID", func(r *changeorder.Record) { r.ID = "cho-1" }},
		{
			"ID with an upper case letter",
			func(r *changeorder.Record) { r.ID = changeorder.ID("cho-" + strings.Repeat("A", 26)) },
		},
		{"title of 201 characters", func(r *changeorder.Record) { r.Title = strings.Repeat("a", 201) }},
		{"title with a newline", func(r *changeorder.Record) { r.Title = "a\nb" }},
		{"title with a right-to-left mark", func(r *changeorder.Record) { r.Title = "a\u202eb" }},
		{
			"description of 16 KiB plus 1",
			func(r *changeorder.Record) { r.Description = strings.Repeat("d", changeorder.MaxDescription+1) },
		},
		{"no units", func(r *changeorder.Record) { r.Units = nil }},
		{"101 units", func(r *changeorder.Record) { r.Units = units(t, 101) }},
		{"duplicate unit", func(r *changeorder.Record) { r.Units = append(r.Units, r.Units[0]) }},
		{"unit of another namespace", func(r *changeorder.Record) { r.Units[1] = unit(t, "beta", "x", "unit-x") }},
		{"unit with no stable ID", func(r *changeorder.Record) { r.Units[1] = unit(t, acme, "x", "") }},
		{"creator with no stable ID", func(r *changeorder.Record) { r.Creator.PrincipalID = "" }},
		{"stored creator with the kind agent", func(r *changeorder.Record) { r.Creator = agentKind }},
		{"stored creator with an agent reference", func(r *changeorder.Record) { r.Creator = agentRef }},
		{"unknown state", func(r *changeorder.Record) { r.State = "merged" }},
		{"version 0", func(r *changeorder.Record) { r.Version = 0 }},
		{"revision 0", func(r *changeorder.Record) { r.Revision = 0 }},
		{"revision 101", func(r *changeorder.Record) { r.Revision = 101 }},
		{"no create time", func(r *changeorder.Record) { r.CreatedAt = time.Time{} }},
		{"update before create", func(r *changeorder.Record) { r.UpdatedAt = t0().Add(-time.Second) }},
		{"bad namespace", func(r *changeorder.Record) { r.Namespace = "Bad Name" }},
		{"closed with no closure", func(r *changeorder.Record) { r.State = changeorder.StateClosed }},
		{"closure on an open order", func(r *changeorder.Record) {
			r.Closure = &changeorder.Closure{By: alice(), Reason: "x", At: t0()}
		}},
		{"closure with no reason", func(r *changeorder.Record) {
			r.State = changeorder.StateClosed
			r.Closure = &changeorder.Closure{By: alice(), Reason: "", At: t0()}
		}},
		{"closure by an agent", func(r *changeorder.Record) {
			r.State = changeorder.StateClosed
			r.Closure = &changeorder.Closure{By: agentRef, Reason: "x", At: t0()}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := validRecord(t)
			tc.edit(&r)

			o, err := changeorder.Restore(r)
			if err == nil {
				t.Fatalf("Restore = %+v, want an error", o)
			}

			if o.ID() != "" || o.Title() != "" {
				t.Fatalf("Restore served a value with an error: %+v", o)
			}

			wantAnyOf(t, err, changeorder.ErrInvalid, changeorder.ErrReasonRequired)
		})
	}
}

func wantAnyOf(t *testing.T, err error, want ...error) {
	t.Helper()

	for _, w := range want {
		if errorsIs(err, w) {
			return
		}
	}

	t.Fatalf("error = %v, want one of %v", err, want)
}

func TestParseIDHostile(t *testing.T) {
	t.Parallel()

	bad := []string{
		"",
		"cho-",
		"cho-abc",
		"chx-" + strings.Repeat("a", 26),
		"cho-" + strings.Repeat("a", 25) + "1",
		"cho-" + strings.Repeat(
			"a",
			25,
		) + "/",
		"cho-" + strings.Repeat("a", 27),
		"cho-" + strings.Repeat("a", 25) + "\x00",
	}

	for _, s := range bad {
		if _, err := changeorder.ParseID(s); !errorsIs(err, changeorder.ErrInvalid) {
			t.Errorf("ParseID(%q) = %v, want ErrInvalid", s, err)
		}
	}
}
