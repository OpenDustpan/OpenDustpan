package dustpan_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

const (
	readerPerson  = "prn-reader"
	readerSubject = "reader"

	jobStartPattern = "POST /api/dustpan/v1/namespaces/{namespace}/jobs"
	jobStartBody    = `{"operation":"plan","unit":{"tool":"opentofu","name":"web"},"location":{"connection":"c",` +
		`"repository":"acme/infra","ref":"main","directory":"infra"},"reason":"test"}`
)

// TestSessionDenialsNameTheConsole sends one write to each adapter that has its
// own enforcement, from the session of a person who can only read. Each denied
// audit entry names the channel console. An adapter that does not mark the
// request as one of a session writes another channel, and then its refusal of an
// old sign-in names no path either.
func TestSessionDenialsNameTheConsole(t *testing.T) {
	t.Parallel()

	const unit = "/api/dustpan/v1/namespaces/{namespace}/units/{unit_id}"

	s := newStaleServer(t)
	s.addReader(t)

	for pattern, body := range map[string]string{
		jobStartPattern: jobStartBody,
		"POST /api/dustpan/v1/namespaces/{namespace}/runner-pools":                 `{"name":"pool"}`,
		"POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/drift-checks": `{}`,
		"POST " + unit + "/triggers":                                               `{}`,
		"PUT " + unit + "/settings":                                                `{}`,
	} {
		before := len(s.readerDenials(t))
		q := staleRequest{headers: nil, query: "", body: body}
		rec := s.send(t, sessionStart{person: readerPerson, provider: "corp", age: time.Minute}, pattern, q)

		// The list is newest first.
		got := s.readerDenials(t)
		got = got[:len(got)-before]
		if !slices.Equal(got, []audit.Channel{audit.ChannelConsole}) {
			t.Errorf("%s = %d %s: channels of the denied entries = %v, want one console",
				pattern, rec.Code, rec.Body.String(), got)
		}
	}
}

// addReader makes a person who can only read the namespace acme.
func (s staleServer) addReader(t *testing.T) {
	t.Helper()

	entry := auditSessionStart(s.sessions.Now())

	reader := principal.Principal{
		CreatedAt: entry.At, UpdatedAt: entry.At, DisabledAt: time.Time{}, ID: readerPerson, Subject: readerSubject,
		DisplayName: readerSubject, Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "",
		GroupCount: 0, BreakGlass: false,
	}

	entry.Object = principal.Ref(reader.ID)
	if err := s.store.CreatePrincipal(t.Context(), reader, entry); err != nil {
		t.Fatalf("make the reader: %v", err)
	}

	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: entry.At, Condition: nil, Object: identity.ServerObject(), ID: "grt-reader",
		Role: access.RoleViewer, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: reader.ID},
	}
	entry.Object = access.GrantRef(grant)

	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}
	if err := s.store.CreateGrant(t.Context(), grant, fence, entry, nil); err != nil {
		t.Fatalf("make the grant of the reader: %v", err)
	}
}

// readerDenials returns the channels of the denied entries of the reader in
// the namespace acme, newest first.
func (s staleServer) readerDenials(t *testing.T) []audit.Channel {
	t.Helper()

	listing, err := s.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	out := make([]audit.Channel, 0, len(listing.Entries))

	for i := range listing.Entries {
		if e := &listing.Entries[i]; e.Subject == readerSubject && e.Outcome == audit.OutcomeDenied {
			out = append(out, e.Channel)
		}
	}

	return out
}

// TestJobStartMeetsTheSignInAge sets an access limit that refuses an old
// sign-in. The start of a job from a console session meets it with the real
// age of the sign-in: the limit lets a recent sign-in pass and refuses an old
// one. The limit names the start only: a limit on each action also hides the unit, and
// the answer is then 404. A later check refuses the job of the recent sign-in with another code.
func TestJobStartMeetsTheSignInAge(t *testing.T) {
	t.Parallel()

	s := newStaleServer(t)

	limit := gate.AccessLimit{
		Scope: gate.InstallationScope(), ID: "recent", Version: 0,
		Policy: `forbid (principal, action == OpenDustpan::Action::"unit:run-plan", resource) ` +
			`unless { context.authAgeSeconds < 900 };`,
	}
	entry := auditSessionStart(s.sessions.Now())
	entry.Object = "access-limit:recent"

	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}
	if _, err := s.store.AccessLimits().Put(t.Context(), limit, 0, fence, entry); err != nil {
		t.Fatalf("make the access limit: %v", err)
	}

	start := staleRequest{headers: map[string]string{"Idempotency-Key": "start"}, query: "", body: jobStartBody}

	for _, tc := range []struct {
		age     time.Duration
		limited bool
	}{{time.Minute, false}, {time.Hour, true}} {
		rec := s.send(t, sessionStart{person: consolePerson, provider: "corp", age: tc.age}, jobStartPattern, start)

		if strings.Contains(rec.Body.String(), "gate.limited") != tc.limited {
			t.Errorf("start with a sign-in %s old = %d %s, want a refusal of the limit: %t",
				tc.age, rec.Code, rec.Body.String(), tc.limited)
		}
	}
}
