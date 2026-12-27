package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// expiryTestNow returns the fixed time of the access service in the tests of
// the expiry of a grant. A test does not read the wall clock.
func expiryTestNow() time.Time {
	return time.Date(2031, time.March, 4, 5, 6, 7, 0, time.UTC)
}

// newExpiryFixture returns an access fixture whose access service runs on
// the fixed time expiryTestNow().
func newExpiryFixture(t *testing.T) accessFixture {
	t.Helper()

	return newAccessFixtureClock(
		t,
		func(st *sqlite.Store) auditStore { return st },
		expiryTestNow,
		nil,
	)
}

// grantTotal returns the number of grants on the installation.
func grantTotal(t *testing.T, f accessFixture) int64 {
	t.Helper()

	var list grantListDoc
	f.as(t, "ann", apiCall{http.MethodGet, "/api/server/grants", "", http.StatusOK}, &list)

	return list.Total
}

const expiryCanary = "invalid-expiry-canary"

// TestCreateGrantRejectsHostileExpiry sends a bad expiresAt straight to the
// route of a grant. Each answers 400 and stores no grant. The text of the
// answer shows that the check of the route refused it, so the test fails when
// the check of the route is removed.
func TestCreateGrantRejectsHostileExpiry(t *testing.T) {
	t.Parallel()

	now := expiryTestNow()

	// byHandler is true when the check of the route, and not the body decoder,
	// must refuse the case. The service refuses a bad time too, with other
	// text, so the text of the answer shows which layer refused.
	tests := []struct {
		name      string
		body      string
		byHandler bool
	}{
		{"a time in the past", `"expiresAt":"` + now.Add(-time.Hour).Format(time.RFC3339) + `"`, true},
		{"the time now", `"expiresAt":"` + now.Format(time.RFC3339) + `"`, true},
		{"367 days ahead", `"expiresAt":"` + now.Add(367*24*time.Hour).Format(time.RFC3339) + `"`, true},
		{"input text", `"expiresAt":"` + expiryCanary + `"`, true},
		{"an empty string", `"expiresAt":""`, true},
		{"a number", `"expiresAt":` + strconv.FormatInt(now.Add(time.Hour).Unix(), 10), false},
		{"year 10000", `"expiresAt":"10000-01-01T00:00:00Z"`, true},
		{"null text", `"expiresAt":"null"`, true},
		{"a date with no time", `"expiresAt":"2999-01-01"`, true},
		{"offset hour 24", `"expiresAt":"2031-03-06T12:00:00+24:00"`, true},
		{"offset minute 60", `"expiresAt":"2031-03-06T12:00:00-00:60"`, true},
		{"comma fraction", `"expiresAt":"2031-03-06T12:00:00,123Z"`, true},
		{"one digit hour", `"expiresAt":"2031-03-06T9:00:00Z"`, true},
		{"hour 24", `"expiresAt":"2031-03-06T24:00:00Z"`, true},
		{"minute 60", `"expiresAt":"2031-03-06T12:60:00Z"`, true},
		{"leap second", `"expiresAt":"2031-03-06T23:59:60Z"`, true},
		{"month 13", `"expiresAt":"2031-13-06T12:00:00Z"`, true},
		{"day 32", `"expiresAt":"2031-03-32T12:00:00Z"`, true},
		{"no offset", `"expiresAt":"2031-03-06T12:00:00"`, true},
		{"lowercase t and z", `"expiresAt":"2031-03-06t12:00:00z"`, true},
		{"trailing line break", `"expiresAt":"2031-03-06T12:00:00Z\n"`, true},
		{"10-digit fraction", `"expiresAt":"2031-03-06T12:00:00.0000000001Z"`, true},
		{"1000-digit fraction", `"expiresAt":"2031-03-06T12:00:00.` + strings.Repeat("0", 999) + `1Z"`, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newExpiryFixture(t)
			f.seedSessionAdmin(t, "ann")
			cookie, csrf := f.sessionOf(t, "ann", f.sessions.Now())
			before := grantTotal(t, f)

			entriesBefore := len(grantServerEntries(t, f))
			var body json.RawMessage
			f.asSessionCookie(t, cookie, csrf, apiCall{
				http.MethodPost, "/api/server/grants",
				`{"subject":"principal:prn-olga","role":"viewer",` + tc.body + `}`, http.StatusBadRequest,
			}, &body)

			answer := grantExpiryError(t, body)

			want := `invalid grant body: provide {"subject":"principal:<id>|group:<id>#member","role":"..."}, ` +
				`and "trustIdentityProvider" as true or false for a group`
			wantCode := ""
			if tc.byHandler {
				wantCode = "request.body-invalid"
				want = "invalid expiresAt: provide an RFC 3339 time after the server time and at most 366 days after it"
			}
			if answer.Code != http.StatusBadRequest || answer.Message != want || len(answer.ErrorArgs) != 0 ||
				answer.ErrorCode != wantCode {
				t.Error("wrong grant refusal status, message, error code or arguments")
			}

			checkGrantExpiryRefusalEntry(t, f, entriesBefore)

			if after := grantTotal(t, f); after != before {
				t.Fatalf("grants = %d after the refusal, want %d", after, before)
			}
		})
	}
}

func grantExpiryError(t *testing.T, body json.RawMessage) apiError {
	t.Helper()

	var fields map[string]json.RawMessage
	decodeInto(t, string(body), &fields)
	for key := range fields {
		switch key {
		case "code", "message", "errorCode", "errorArgs":
		default:
			t.Fatal("unexpected field in the grant refusal")
		}
	}
	if strings.Contains(string(body), expiryCanary) {
		t.Fatal("grant refusal includes the expiry input")
	}
	var answer apiError
	decodeInto(t, string(body), &answer)
	return answer
}

func checkGrantExpiryRefusalEntry(t *testing.T, f accessFixture, before int) {
	t.Helper()

	entries := grantServerEntries(t, f)
	if len(entries) != before+1 {
		t.Fatalf("new installation entries = %d, want one", len(entries)-before)
	}
	e := entries[0]
	if strings.Contains(fmt.Sprintf("%+v", e), expiryCanary) {
		t.Fatal("audit entry includes the expiry input")
	}
	if e.Outcome != audit.OutcomeFailure || e.Namespace != audit.ServerScope || e.Reason != "" ||
		e.Subject != "ann" || e.Action != string(identity.ActionServerManageAccess) ||
		e.Object != "grants "+identity.ServerObject().String() || e.ObjectID != "" {
		t.Fatal("want one failed grant creation on the installation without a grant ID or input text")
	}
}

// grantExpiryDoc is a grant answer with its expiresAt.
type grantExpiryDoc struct {
	ID        string  `json:"id"`
	ExpiresAt *string `json:"expiresAt"`
}

// TestCreateGrantExpiresAtRoundTrip creates a grant with a good expiresAt.
// The answer and the list name the same time, and a grant with no expiresAt
// answers no field.
func TestCreateGrantExpiresAtRoundTrip(t *testing.T) {
	t.Parallel()

	f := newExpiryFixture(t)
	want := expiryTestNow().Add(48 * time.Hour).Truncate(time.Millisecond)

	var created grantExpiryDoc
	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/grants",
		`{"subject":"principal:prn-olga","role":"viewer","expiresAt":"` + want.Format(time.RFC3339Nano) + `"}`,
		http.StatusCreated,
	}, &created)

	if created.ExpiresAt == nil {
		t.Fatal("the answer has no expiresAt")
	}

	got, err := time.Parse(time.RFC3339, *created.ExpiresAt)
	if err != nil || !got.Equal(want) {
		t.Fatalf("expiresAt = %q (%v), want %s", *created.ExpiresAt, err, want.Format(time.RFC3339Nano))
	}

	var plain grantExpiryDoc
	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/grants", `{"subject":"principal:prn-olga","role":"admin"}`, http.StatusCreated,
	}, &plain)

	if plain.ExpiresAt != nil {
		t.Fatalf("a grant with no expiry answers expiresAt %q", *plain.ExpiresAt)
	}

	checkCallerExpiry(t, f, created.ID, plain.ID, want)
}

func checkCallerExpiry(t *testing.T, f accessFixture, expiring, permanent string, want time.Time) {
	t.Helper()

	var foundExpiry, foundPermanent bool
	for _, row := range reviewRowsAsMap(t, f, "olga", "/api/dustpan/v1/me/grants") {
		switch row["grantID"] {
		case expiring:
			foundExpiry = true
			if row["expiresAt"] != want.Format(time.RFC3339Nano) {
				t.Errorf("expiresAt = %v, want %s", row["expiresAt"], want)
			}
		case permanent:
			foundPermanent = true
			if _, ok := row["expiresAt"]; ok {
				t.Error("permanent grant returned expiresAt")
			}
		default:
			continue
		}
	}

	if !foundExpiry || !foundPermanent {
		t.Error("caller did not see both grants")
	}
}

// TestCreateGrantNormalizesExpiry checks offsets and sub-millisecond fractions
// against the UTC time returned by the grant route.
func TestCreateGrantNormalizesExpiry(t *testing.T) {
	t.Parallel()

	const want = "2031-03-06T12:00:00.123Z"

	for _, input := range []string{
		"2031-03-06T17:30:00.123456789+05:30",
		"2031-03-06T08:30:00.123-03:30",
		"2031-03-07T11:59:00.123+23:59",
		"2031-03-06T12:00:00.123-00:00",
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()

			f := newExpiryFixture(t)
			var created grantExpiryDoc
			f.as(t, "ann", apiCall{
				http.MethodPost, "/api/server/grants",
				`{"subject":"principal:prn-olga","role":"viewer","expiresAt":"` + input + `"}`,
				http.StatusCreated,
			}, &created)

			if created.ExpiresAt == nil {
				t.Fatal("the answer has no expiresAt")
			}
			if *created.ExpiresAt != want {
				t.Fatalf("expiresAt = %q, want %q", *created.ExpiresAt, want)
			}
		})
	}
}

// expiryReviewRowDoc is a review row with its end time.
type expiryReviewRowDoc struct {
	ExpiresAt        string `json:"expiresAt"`
	EffectiveUntilMs *int64 `json:"effectiveUntilMs"`
	GrantID          string `json:"grantID"`
}

// expiryReviewDoc is a review answer with the end time of each row.
type expiryReviewDoc struct {
	Grants []expiryReviewRowDoc `json:"grants"`
}

// TestReviewHistoryEndsAnExpiredGrantAtItsExpiry ends a grant by expiry. The
// history row has effectiveUntilMs equal to the expiry of the grant.
func TestReviewHistoryEndsAnExpiredGrantAtItsExpiry(t *testing.T) {
	t.Parallel()

	f := newExpiryFixture(t)
	expiry := expiryTestNow().Add(time.Hour + 123*time.Millisecond)

	var created grantExpiryDoc
	f.as(t, "ann", apiCall{
		http.MethodPost, "/api/server/namespaces/acme/grants",
		`{"subject":"principal:prn-olga","role":"viewer","expiresAt":"` + expiry.Format(time.RFC3339Nano) + `"}`,
		http.StatusCreated,
	}, &created)

	at := expiry.Add(time.Minute)
	fence, e := storetest.GrantWrite(t, f.store, identity.NamespaceObject("acme"), at, "grant:"+created.ID)

	ids, err := f.store.ExpireGrants(t.Context(), fence, at, 10, e)
	if err != nil {
		t.Fatalf("expire grants: %v", err)
	}

	if len(ids) != 1 || ids[0] != created.ID {
		t.Fatalf("expired = %v, want [%s]", ids, created.ID)
	}

	var doc expiryReviewDoc

	to := strconv.FormatInt(at.Add(time.Hour).UnixMilli(), 10)
	path := "/api/dustpan/v1/namespaces/acme/access-review?from=0&to=" + to
	f.as(t, "alice", apiCall{http.MethodGet, path, "", http.StatusOK}, &doc)

	for _, row := range doc.Grants {
		if row.GrantID != created.ID {
			continue
		}

		if row.ExpiresAt != expiry.Format(time.RFC3339Nano) {
			t.Errorf("history expiresAt = %q, want %s", row.ExpiresAt, expiry.Format(time.RFC3339Nano))
		}
		if row.EffectiveUntilMs == nil || *row.EffectiveUntilMs != expiry.UnixMilli() {
			t.Fatalf("effectiveUntilMs = %v, want %d", row.EffectiveUntilMs, expiry.UnixMilli())
		}

		return
	}

	t.Fatalf("no history row for grant %s in %d rows", created.ID, len(doc.Grants))
}

func TestSiteAdministratorCannotGiveGrantExpiryRole(t *testing.T) {
	t.Parallel()

	f := newExpiryFixture(t)
	f.seed(t, "site", access.RoleSiteAdministrator, identity.ServerObject())
	cookie, csrf := f.sessionOf(t, "site", f.sessions.Now())
	before := grantTotal(t, f)
	n := len(grantServerEntries(t, f))

	var body json.RawMessage
	f.asSessionCookie(t, cookie, csrf, apiCall{
		http.MethodPost, "/api/server/grants",
		`{"subject":"principal:prn-bob","role":"housekeeping-grant-expiry","expiresAt":"2031-03-05T05:06:07Z"}`,
		http.StatusForbidden,
	}, &body)
	answer := grantExpiryError(t, body)
	entries := grantServerEntries(t, f)
	const want = `grant gives more than the granter holds: site does not hold server:expire-grants on "@server"`
	if answer.Code != http.StatusForbidden || answer.Message != want || answer.ErrorCode != "" ||
		len(answer.ErrorArgs) != 0 {
		t.Error("want a refusal for the missing server:expire-grants action")
	}
	if grantTotal(t, f) != before {
		t.Fatal("the refused grant changed the grant count")
	}
	if len(entries) <= n {
		t.Fatal("no audit entry for the refused grant")
	}
	checkGrantExpiryDenial(t, entries[:len(entries)-n])
}

func checkGrantExpiryDenial(t *testing.T, entries []audit.Entry) {
	t.Helper()
	const reason = "outside the reach of the caller: server:expire-grants on the installation"
	// This first refusal records both the escalation denial and the failed
	// grant change. Count each outcome without assuming an order.
	denied, failed := 0, 0
	for i := range entries {
		e := &entries[i]
		checkGrantExpiryActor(t, e)
		switch e.Outcome {
		case audit.OutcomeDenied:
			denied++
			if e.Object != "@server" || e.Reason != reason+" on POST /api/server/grants" {
				t.Fatal("wrong object or reason for the grant denial")
			}
		case audit.OutcomeFailure:
			failed++
			if e.Object != "grants @server principal:prn-bob housekeeping-grant-expiry" || e.Reason != reason {
				t.Fatal("wrong object or reason for the failed grant change")
			}
		case audit.OutcomeSuccess:
			t.Fatal("success entry for the refused grant")
		default:
			t.Fatal("unexpected audit outcome for the refused grant")
		}
	}
	if denied != 1 || failed != 1 {
		t.Fatalf("denials = %d, failed changes = %d, want one of each", denied, failed)
	}
}

func checkGrantExpiryActor(t *testing.T, e *audit.Entry) {
	t.Helper()
	if e.Namespace != audit.ServerScope || e.Subject != "site" ||
		e.Action != string(identity.ActionServerManageAccess) || e.ObjectID != "" {
		t.Fatal("wrong scope, caller, action or grant ID for the refused grant")
	}
}
