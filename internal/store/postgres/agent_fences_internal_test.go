package postgres

// Hostile checks of grantFences and checkEntryFences, each called alone with
// a write or entries that the other layers would refuse first: the connect
// service, the checks of the transaction, and the audit append. The helpers
// are unexported, so this file is an internal test. It needs no database.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// fenceTestAt returns the time of each record of the fence tests.
func fenceTestAt() time.Time {
	return time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
}

// fenceTestEntry returns a valid audit entry in the scope ns for object.
func fenceTestEntry(ns namespace.Name, object string) audit.Entry {
	return audit.Entry{
		At: fenceTestAt(), Namespace: ns, Subject: "admin", IDPSubject: "", TokenID: "",
		Action: "server:manage-agent", Object: object, Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "192.0.2.1", UserAgent: "fences", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "",
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "",
		Reason: "", Origin: nil,
	}
}

// fenceTestWrite builds a connect write with one ceiling grant on obj that
// carries fence. NewConnectWrite does not check fences, so a hostile fence
// reaches grantFences.
func fenceTestWrite(t *testing.T, obj identity.Object, fence namespace.Fence) agent.ConnectWrite {
	t.Helper()

	p := principal.Principal{
		CreatedAt: fenceTestAt(), UpdatedAt: fenceTestAt(), DisabledAt: time.Time{}, ID: "prn-agent",
		Subject: principal.AgentSubject, DisplayName: "agent", Kind: principal.KindAgent,
		Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
	}
	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: fenceTestAt(), Condition: nil, Object: obj, ID: "grt-fence-1",
		Role: access.RoleAgentTools, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: p.ID},
	}
	allow := access.GrantCheck(func(context.Context, access.GrantReads) error { return nil })
	entries := []audit.Entry{
		fenceTestEntry(audit.ServerScope, principal.Ref(p.ID)),
		fenceTestEntry(audit.ServerScope, "agent:"+p.ID),
		fenceTestEntry(audit.ServerScope, "agent:"+p.ID+"#sponsor:prn-a"),
		fenceTestEntry(audit.ServerScope, access.GrantIDRef(grant.ID)),
	}

	w, err := agent.NewConnectWrite(p, []string{"prn-a"}, []agent.GrantWrite{
		{Grant: grant, Fence: fence, Check: allow},
	}, entries)
	if err != nil {
		t.Fatalf("NewConnectWrite = %v, want nil", err)
	}

	return w
}

// TestGrantFencesRefusesAFenceOfAnotherScope sends each grant whose fence does
// not match its object to grantFences alone. Each is refused with
// access.ErrInvalid. A grant on a namespace with its own fence passes, and its
// fence is returned.
func TestGrantFencesRefusesAFenceOfAnotherScope(t *testing.T) {
	t.Parallel()

	acme := identity.NamespaceObject("acme")
	acmeFence := namespace.Fence{Namespace: "acme", FailoverVersion: 3}

	cases := []struct {
		name  string
		obj   identity.Object
		fence namespace.Fence
	}{
		{name: "a grant on the installation with a fence", obj: identity.ServerObject(), fence: acmeFence},
		{
			name: "a grant on a namespace with no fence", obj: acme,
			fence: namespace.Fence{Namespace: "", FailoverVersion: 0},
		},
		{
			name: "a grant on a namespace with the fence of another", obj: acme,
			fence: namespace.Fence{Namespace: "beta", FailoverVersion: 3},
		},
	}

	for _, tc := range cases {
		if _, err := grantFences(fenceTestWrite(t, tc.obj, tc.fence)); !errors.Is(err, access.ErrInvalid) {
			t.Errorf("grantFences of %s = %v, want ErrInvalid", tc.name, err)
		}
	}

	got, err := grantFences(fenceTestWrite(t, acme, acmeFence))
	if err != nil || got["acme"] != acmeFence {
		t.Errorf("grantFences of a matching fence = %v, %v, want the fence of acme", got, err)
	}
}

// TestCheckEntryFencesRefusesAnEntryOutsideTheFences sends each hostile entry
// to checkEntryFences alone. Each is refused with audit.ErrInvalidEntry: an
// entry on a namespace that no grant names, an entry on a namespace whose fence
// names another namespace, and an entry that does not validate. An entry in
// @server and an entry on a fenced namespace pass.
func TestCheckEntryFencesRefusesAnEntryOutsideTheFences(t *testing.T) {
	t.Parallel()

	fences := map[string]namespace.Fence{
		"acme": {Namespace: "acme", FailoverVersion: 1},
		"beta": {Namespace: "gamma", FailoverVersion: 1},
	}
	invalid := fenceTestEntry(audit.ServerScope, "agent:prn-agent")
	invalid.Action = ""

	cases := []struct {
		name  string
		entry audit.Entry
	}{
		{name: "a namespace that no grant names", entry: fenceTestEntry("other", "agent:prn-agent")},
		{name: "a fence of another namespace", entry: fenceTestEntry("beta", "agent:prn-agent")},
		{name: "an entry in @server that does not validate", entry: invalid},
	}

	for _, tc := range cases {
		err := checkEntryFences([]audit.Entry{tc.entry}, fences)
		if !errors.Is(err, audit.ErrInvalidEntry) {
			t.Errorf("checkEntryFences of %s = %v, want ErrInvalidEntry", tc.name, err)
		}
	}

	good := []audit.Entry{
		fenceTestEntry(audit.ServerScope, "agent:prn-agent"),
		fenceTestEntry("acme", "agent:prn-agent"),
	}
	if err := checkEntryFences(good, fences); err != nil {
		t.Errorf("checkEntryFences of good entries = %v, want nil", err)
	}
}

// TestCheckEntryFencesRefusesAnUnnamedNamespaceItself proves that the check of
// a namespace that no ceiling grant names refuses the entry by itself, with
// its own message. checkFencedEntry refuses the same entry with another
// message, so this test fails when the own check is removed, even while
// checkFencedEntry still refuses.
func TestCheckEntryFencesRefusesAnUnnamedNamespaceItself(t *testing.T) {
	t.Parallel()

	fences := map[string]namespace.Fence{"acme": {Namespace: "acme", FailoverVersion: 1}}

	err := checkEntryFences([]audit.Entry{fenceTestEntry("other", "agent:prn-agent")}, fences)
	if err == nil {
		t.Fatal("checkEntryFences of a namespace that no grant names = nil, want the refusal of that check")
	}

	if !errors.Is(err, audit.ErrInvalidEntry) || !strings.Contains(err.Error(), "which no ceiling grant names") {
		t.Fatalf("checkEntryFences of a namespace that no grant names = %v, want the refusal of that check", err)
	}
}
