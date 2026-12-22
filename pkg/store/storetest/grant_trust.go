package storetest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// errGrantTrustCheck is the refusal of a check in these cases.
var errGrantTrustCheck = errors.New("storetest: the check refuses")

// trustGrant returns a grant of the operator role on the installation to the
// group.
func trustGrant(id, groupID string) access.Grant {
	return access.Grant{
		ExpiresAt: nil, CreatedAt: now(), Condition: nil, Object: identity.ServerObject(), ID: "grt-" + id,
		Role: access.RoleInstallationOperator, CreatedBy: "ann",
		Subject: access.Subject{Kind: access.SubjectGroup, ID: groupID},
	}
}

// trustOfAnn returns the trust that ann set now.
func trustOfAnn(t *testing.T) principal.GroupTrust {
	t.Helper()

	trust, err := principal.NewGroupTrust("ann", now())
	if err != nil {
		t.Fatalf("new trust: %v", err)
	}

	return trust
}

// trustState reads the trust state of the group in the transaction of a grant
// that its check then refuses.
func (c *coverConcurrent) trustState(t *testing.T, groupID string) (principal.GroupTrust, bool, error) {
	t.Helper()

	var (
		trust   principal.GroupTrust
		managed bool
		readErr error
	)

	check := func(ctx context.Context, r access.GrantReads) error {
		reads, ok := r.(access.ReachReads)
		if !ok {
			t.Error("the reads of the write do not implement access.ReachReads")

			return errGrantTrustCheck
		}

		trust, managed, readErr = reads.GroupTrustState(ctx, groupID)

		return errGrantTrustCheck
	}

	g := trustGrant("read", groupID)
	fence, e := GrantWrite(t, c.st, g.Object, now(), "grant:read")

	if err := c.st.CreateGrant(t.Context(), g, fence, e, check); !errors.Is(err, errGrantTrustCheck) {
		t.Fatalf("grant with a refusing check: err = %v", err)
	}

	return trust, managed, readErr
}

// addMemberOf adds a new person to the group with the source and the state.
func (c *coverConcurrent) addMemberOf(
	t *testing.T, groupID, subject string, source principal.MembershipSource, state principal.MembershipState,
) {
	t.Helper()

	m := principal.Membership{
		AddedAt: now(), SuspendedAt: time.Time{}, GroupID: groupID, PrincipalID: c.personOf(t, subject).ID,
		Source: source, SourceID: "corp", State: state, Pinned: false,
	}
	if source == principal.MembershipSourceLocal {
		m.SourceID = ""
	}

	if state == principal.MembershipStateSuspended {
		m.SuspendedAt = now()
	}

	allow := func(context.Context, principal.GroupReads) error { return nil }
	if err := c.st.AddMember(t.Context(), m, ServerChange(now(), "group:"+groupID), allow, nil); err != nil {
		t.Fatalf("add the member %q: %v", subject, err)
	}
}

func testGroupTrustState(t *testing.T, c *coverConcurrent) {
	t.Helper()

	if _, _, err := c.trustState(t, "grp-none"); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("a missing group: err = %v, want ErrNotFound", err)
	}

	local := c.groupOf(t, "local-only")
	c.addMemberOf(t, local.ID, "bob", principal.MembershipSourceLocal, principal.MembershipStateActive)

	if trust, managed, err := c.trustState(t, local.ID); err != nil || managed || trust.Trusted() {
		t.Fatalf("a group with a local member = %+v, %t, %v", trust, managed, err)
	}

	for i, source := range []principal.MembershipSource{
		principal.MembershipSourceClaim, principal.MembershipSourceSCIM, principal.MembershipSourceLDAP,
	} {
		state := []principal.MembershipState{principal.MembershipStateActive, principal.MembershipStateSuspended}[i%2]
		g := c.groupOf(t, "from-"+string(source))
		c.addMemberOf(t, g.ID, "person-"+string(source), source, state)

		if _, managed, err := c.trustState(t, g.ID); err != nil || !managed {
			t.Fatalf("a group with a %s member of the source %s: managed = %t, %v", state, source, managed, err)
		}
	}
}

func testGrantWithTrust(t *testing.T, c *coverConcurrent) {
	t.Helper()

	g := c.groupOf(t, "ops")
	allow := func(context.Context, access.GrantReads) error { return nil }

	for _, step := range []struct {
		trust     principal.GroupTrust
		role      string
		old, next string
	}{
		{trust: principal.GroupTrust{}, role: access.RoleInstallationOperator, old: "off", next: "off"},
		{trust: trustOfAnn(t), role: access.RoleAuditor, old: "off", next: "on"},
		{trust: principal.GroupTrust{}, role: access.RoleViewer, old: "on", next: "off"},
	} {
		grant := trustGrant("trust-"+step.role, g.ID)
		grant.Role = step.role

		err := c.st.CreateGrantWithTrust(t.Context(), grant,
			access.TrustDecision{Trust: step.trust, Entry: ServerChange(now(), principal.GroupRef(g.ID))},
			ServerChange(now(), access.GrantRef(grant)), allow)
		if err != nil {
			t.Fatalf("grant %s with a trust: %v", step.role, err)
		}

		if _, err = c.st.GetGrant(t.Context(), grant.ID); err != nil {
			t.Fatalf("read the grant: %v", err)
		}

		trust, _, err := c.trustState(t, g.ID)
		if err != nil || trust.SetBy() != step.trust.SetBy() {
			t.Fatalf("trust = %+v, %v; want the setter %q", trust, err, step.trust.SetBy())
		}

		entries := c.serverEntries(t)
		if len(entries) < 2 || entries[0].Object != access.GrantRef(grant) ||
			!slices.ContainsFunc(entries[1].Changes, func(ch audit.Change) bool {
				return ch.Key == principal.GroupTrustChangeKey && ch.Old != nil && *ch.Old == step.old &&
					ch.New == step.next
			}) {
			t.Fatalf(
				"the newest entries = %+v, want the grant and the trust from %s to %s",
				entries,
				step.old,
				step.next,
			)
		}
	}
}

// serverEntries returns the newest entries of the scope @server.
func (c *coverConcurrent) serverEntries(t *testing.T) []audit.Entry {
	t.Helper()

	listing, err := c.st.List(t.Context(), audit.ServerScope, audit.Page{Size: 2, Before: 0})
	if err != nil {
		t.Fatalf("read the audit log: %v", err)
	}

	return listing.Entries
}

func testGrantWithTrustRefused(t *testing.T, c *coverConcurrent) {
	t.Helper()

	g := c.groupOf(t, "ops")
	person := c.personOf(t, "bob")
	allow := func(context.Context, access.GrantReads) error { return nil }
	refuse := func(context.Context, access.GrantReads) error { return errGrantTrustCheck }
	good := ServerChange(now(), principal.GroupRef(g.ID))

	badEntry := good
	badEntry.Action = ""

	inNamespace := trustGrant("ns", g.ID)
	inNamespace.Object, inNamespace.Role = identity.NamespaceObject("acme"), access.RoleViewer

	toPerson := trustGrant("person", person.ID)
	toPerson.Subject.Kind = access.SubjectPrincipal

	tests := []struct {
		check access.GrantCheck
		want  error
		name  string
		entry audit.Entry
		grant access.Grant
	}{
		{name: "a nil check", grant: trustGrant("nil", g.ID), entry: good, check: nil, want: access.ErrInvalid},
		{name: "a refusing check", grant: trustGrant("no", g.ID), entry: good, check: refuse, want: errGrantTrustCheck},
		{name: "a grant in a namespace", grant: inNamespace, entry: good, check: allow, want: access.ErrInvalid},
		{name: "a grant to a principal", grant: toPerson, entry: good, check: allow, want: access.ErrInvalid},
		{
			name: "a bad entry of the trust", grant: trustGrant("bad", g.ID), entry: badEntry, check: allow,
			want: audit.ErrInvalidEntry,
		},
	}

	for i := range tests {
		tc := &tests[i]
		err := c.st.CreateGrantWithTrust(
			t.Context(), tc.grant, access.TrustDecision{Trust: trustOfAnn(t), Entry: tc.entry},
			ServerChange(now(), access.GrantRef(tc.grant)), tc.check,
		)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}

		if _, err := c.st.GetGrant(t.Context(), tc.grant.ID); !errors.Is(err, access.ErrNotFound) {
			t.Errorf("%s: read the grant: err = %v, want ErrNotFound", tc.name, err)
		}

		if trust, _, err := c.trustState(t, g.ID); err != nil || trust.Trusted() {
			t.Errorf("%s: trust = %+v, %v; want none", tc.name, trust, err)
		}
	}
}
