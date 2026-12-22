package audit_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// TestExportRefusesAQueryItCannotRead proves that the export refuses a query
// that does not give one readable value for each bound, or that holds an
// unknown name. It refuses before it writes its audit entry and before it sends
// a line. The parser leaves out a pair that it cannot read, so without the
// refusal the export drops the bound and sends more entries than the caller
// asked for.
func TestExportRefusesAQueryItCannotRead(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, query string }{
		{name: "a from with a bad escape", query: "from=9000%zz"},
		{name: "a to with a percent sign at the end", query: "to=1%"},
		{name: "a from with a semicolon", query: "from=9000;to=1"},
		{name: "a fromSequence with a bad escape", query: "fromSequence=2%zz"},
		{name: "a format with a semicolon", query: "format=cef;x"},
		{name: "a bad pair that names no parameter", query: "%zz=1"},
		{name: "two from values", query: "from=0&from=9000"},
		{name: "two to values", query: "to=9000&to=1"},
		{name: "two fromSequence values", query: "fromSequence=1&fromSequence=2"},
		{name: "two format values", query: "format=json&format=cef"},
		{name: "two organizations", query: "organization=globex"},
		{name: "a from with a capital letter", query: "From=9000"},
		{name: "a fromSequence in lower case", query: "fromsequence=2"},
		{name: "a from with a space", query: "from%20=9000"},
		{name: "a filter of the entry list", query: "objectID=id-first"},
		{name: "an empty from", query: "from="},
		{name: "an empty to", query: "to="},
		{name: "an empty fromSequence", query: "fromSequence="},
		{name: "an empty format", query: "format="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			handler, store := newEnforcingHandler(t, &recordingAuthorizer{calls: nil})
			seedEntry(t, store, "acme", "first")
			seedEntry(t, store, "acme", "second")

			req := authedRequest(t, "/api/audit/export")
			req.URL.RawQuery = "organization=acme&" + tc.query

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "request.invalid-query") {
				t.Fatalf("answer = %d %s, want 400 request.invalid-query", rec.Code, rec.Body)
			}

			if n := storedExports(t, store); n != 0 {
				t.Fatalf("the refused export wrote %d audit entries of an export, want none", n)
			}
		})
	}
}

// storedExports counts the audit entries of an export in the namespace acme.
func storedExports(t *testing.T, store audit.Store) int {
	t.Helper()

	listing, err := store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries: %v", err)
	}

	n := 0

	for i := range listing.Entries {
		if listing.Entries[i].Kind == audit.KindAuditRead {
			n++
		}
	}

	return n
}
