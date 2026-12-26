package dustpan_test

import (
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestEverySessionEntryNamesTheConsole sends each private route of the server
// one request with an empty JSON object, from the console session of a person
// who can only read, and then from the one of the administrator. Each request
// declares another channel. Each audit entry that such a request writes must
// have the channel console, because the session cookie signed it in. Most
// writes refuse the empty object, so the test covers refusals and reads. A
// change needs its own case.
//
// The clock of the limit on repeated denials stands still. So no request writes
// the count of the earlier requests, which has no channel of its own.
func TestEverySessionEntryNamesTheConsole(t *testing.T) {
	t.Parallel()

	s := newStaleServer(t, dustpan.WithDenialClock(fixedDenialTime))
	s.addReader(t)

	log := s.newEntryReader(t)

	for _, tc := range []struct{ person, subject string }{
		{person: readerPerson, subject: readerSubject},
		{person: consolePerson, subject: consoleSubject},
	} {
		total := 0

		for _, pattern := range s.patterns {
			total += log.checkChannel(t, sessionStart{person: tc.person, provider: "corp", age: time.Minute},
				tc.subject, pattern, `{}`)
		}

		if total < minSessionEntries {
			t.Errorf(
				"the requests of %s wrote %d audit entries, want at least %d",
				tc.subject,
				total,
				minSessionEntries,
			)
		}
	}
}

func fixedDenialTime() time.Time { return time.Unix(1_790_000_000, 0) }

// minSessionEntries is a count of audit entries that both persons of the sweep
// are above. A sweep that no longer reaches the routes is below it.
const minSessionEntries = 50

// TestDenialCountNamesNoChannel proves what the entry with the count of an ended
// window says. A console session made each refusal, but the count can stand for
// refusals of any channel: the entry has the channel api, and its reason says that
// this is not the source.
func TestDenialCountNamesNoChannel(t *testing.T) {
	t.Parallel()

	var ahead atomic.Int64

	s := newStaleServer(t, dustpan.WithDenialClock(func() time.Time {
		return fixedDenialTime().Add(time.Duration(ahead.Load()))
	}))
	s.addReader(t)

	log := s.newEntryReader(t)
	start := sessionStart{person: readerPerson, provider: "corp", age: time.Minute}

	for range 3 {
		log.checkChannel(t, start, readerSubject, "POST /api/server/namespaces", `{"name":"globex"}`)
	}

	ahead.Store(int64(2 * denylimit.DefaultWindow))
	s.send(t, start, "GET /api/server/principals", staleRequest{headers: nil, query: "", body: ""})

	const want = "2 further refusals in the last window were not recorded one by one; they can come from any channel"

	counts := 0

	for _, e := range log.next(t) {
		if e.Subject != readerSubject || e.Reason != want {
			continue
		}

		counts++

		if e.Channel != audit.ChannelAPI || e.Outcome != audit.OutcomeDenied || e.SourceIP != "" {
			t.Errorf("the count = %+v, want a denied entry with the channel api and no address", e)
		}
	}

	if counts != 1 {
		t.Fatalf("%d entries have the count, want 1", counts)
	}
}

// entryReader reads the audit entries that each request adds.
type entryReader struct {
	server staleServer
	// last holds the newest sequence of each scope that the reader read.
	last map[namespace.Name]int64
}

// newEntryReader returns a reader that starts after the entries of now.
func (s staleServer) newEntryReader(t *testing.T) *entryReader {
	t.Helper()

	r := &entryReader{server: s, last: map[namespace.Name]int64{audit.ServerScope: 0, "acme": 0}}
	r.next(t)

	return r
}

// checkChannel sends one request of the subject and checks the channel of each
// entry of the subject that it wrote. It returns their count.
func (r *entryReader) checkChannel(t *testing.T, start sessionStart, subject, pattern, body string) int {
	t.Helper()

	rec := r.server.send(t, start, pattern,
		staleRequest{headers: map[string]string{"Dustpan-Channel": "mcp"}, query: "", body: body})
	count := 0

	for _, e := range r.next(t) {
		if e.Subject != subject {
			continue
		}

		count++

		if e.Channel != audit.ChannelConsole {
			t.Errorf("%s = %d: the %s entry %s of %s has the channel %q, want console",
				pattern, rec.Code, e.Outcome, e.Action, e.Namespace, e.Channel)
		}
	}

	return count
}

// entryPage is the page size of a read. One request writes few entries.
const entryPage = 10

// next returns the entries of each scope that no earlier call returned.
func (r *entryReader) next(t *testing.T) []*audit.Entry {
	t.Helper()

	var out []*audit.Entry

	for scope, last := range r.last {
		added := r.server.entriesAfter(t, scope, last)
		if len(added) > 0 {
			r.last[scope] = added[0].Sequence
		}

		out = append(out, added...)
	}

	return out
}

// entriesAfter returns the entries of scope with a sequence above last, newest
// first. It reads as many pages as they fill.
func (s staleServer) entriesAfter(t *testing.T, scope namespace.Name, last int64) []*audit.Entry {
	t.Helper()

	var out []*audit.Entry

	page := audit.Page{Size: entryPage, Before: 0}

	for {
		listing, err := s.store.List(t.Context(), scope, page)
		if err != nil {
			t.Fatalf("list the audit log of %s: %v", scope, err)
		}

		for i := range listing.Entries {
			e := &listing.Entries[i]
			if e.Sequence <= last {
				return out
			}

			out = append(out, e)
			page.Before = e.Sequence
		}

		if len(listing.Entries) < entryPage {
			return out
		}
	}
}

// TestSessionChangeNamesTheConsole proves that an audit export, and the start
// and the end of a freeze, have the channel console when a console session made
// the request, although the client declares another one.
func TestSessionChangeNamesTheConsole(t *testing.T) {
	t.Parallel()

	const freezes = "/api/dustpan/v1/namespaces/{namespace}/freezes"

	s := newStaleServer(t)
	log := s.newEntryReader(t)
	start := sessionStart{person: consolePerson, provider: "corp", age: time.Minute}

	for _, tc := range []struct{ pattern, body string }{
		{pattern: "GET /api/audit/export?organization=acme", body: ""},
		{pattern: "POST " + freezes, body: `{"reason":"release"}`},
		{pattern: "POST " + freezes + "/current/end", body: ""},
	} {
		if log.checkChannel(t, start, consoleSubject, tc.pattern, tc.body) == 0 {
			t.Errorf("%s wrote no audit entry", tc.pattern)
		}
	}
}
