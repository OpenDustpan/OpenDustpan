package dustpan_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestEverySessionEntryNamesTheConsole sends each route of the server from the
// console session of a person who can only read, and from the one of the
// administrator. Each request declares another channel. Each audit entry of
// the two must have the channel console, because the session cookie signed the
// request in and a client cannot declare that away.
func TestEverySessionEntryNamesTheConsole(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ person, subject string }{
		{person: readerPerson, subject: readerSubject},
		{person: consolePerson, subject: consoleSubject},
	} {
		t.Run(tc.subject, func(t *testing.T) {
			t.Parallel()

			s := newStaleServer(t)
			s.addReader(t)

			total := 0

			for _, pattern := range s.patterns {
				total += s.checkChannel(t, sessionStart{person: tc.person, provider: "corp", age: time.Minute},
					tc.subject, pattern)
			}

			if total == 0 {
				t.Fatal("no request wrote an audit entry")
			}
		})
	}
}

// checkChannel sends one request of the subject and checks the channel of each
// entry of the subject that it wrote. It returns their count.
func (s staleServer) checkChannel(t *testing.T, start sessionStart, subject, pattern string) int {
	t.Helper()

	scopes := []namespace.Name{audit.ServerScope, "acme"}
	last := make(map[namespace.Name]int64, len(scopes))

	for _, scope := range scopes {
		if entries := s.entriesAfter(t, scope, 0); len(entries) > 0 {
			last[scope] = entries[0].Sequence
		}
	}

	rec := s.send(t, start, pattern,
		staleRequest{headers: map[string]string{"Dustpan-Channel": "mcp"}, query: "", body: `{}`})
	count := 0

	for _, scope := range scopes {
		entries := s.entriesAfter(t, scope, last[scope])

		for i := range entries {
			e := &entries[i]
			if e.Subject != subject {
				continue
			}

			count++

			if e.Channel != audit.ChannelConsole {
				t.Errorf("%s = %d: the %s entry %s of %s has the channel %q, want console",
					pattern, rec.Code, e.Outcome, e.Action, scope, e.Channel)
			}
		}
	}

	return count
}

// entriesAfter returns the entries of scope with a sequence above last, newest
// first, from the newest page.
func (s staleServer) entriesAfter(t *testing.T, scope namespace.Name, last int64) []audit.Entry {
	t.Helper()

	listing, err := s.store.List(t.Context(), scope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log of %s: %v", scope, err)
	}

	out := make([]audit.Entry, 0, len(listing.Entries))

	for i := range listing.Entries {
		if listing.Entries[i].Sequence > last {
			out = append(out, listing.Entries[i])
		}
	}

	return out
}

// TestSessionExportNamesTheConsole proves that the entry of an audit export
// from a console session has the channel console, although the client declares
// another one.
func TestSessionExportNamesTheConsole(t *testing.T) {
	t.Parallel()

	s := newStaleServer(t)
	s.addReader(t)

	const export = "GET /api/audit/export?organization=acme"

	start := sessionStart{person: consolePerson, provider: "corp", age: time.Minute}
	if s.checkChannel(t, start, consoleSubject, export) == 0 {
		t.Errorf("%s wrote no audit entry", export)
	}
}
