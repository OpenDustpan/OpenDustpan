package server_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestAddMemberOfAHousekeepingPrincipalIsDenied proves that the route
// refuses each housekeeping principal, and an ID that looks like one, before
// the service runs: the answer is 400 with the code
// principal.reserved-subject, the server scope holds one denied entry on the
// membership and no failure or success entry, and the group has no member.
func TestAddMemberOfAHousekeepingPrincipalIsDenied(t *testing.T) {
	t.Parallel()

	purposes := principal.HousekeepingPurposes()
	ids := make([]string, 0, len(purposes)+2)
	ids = append(ids, "PRN-HOUSEKEEPING-token-sweep", "prn-housekeeping-unknown")

	for _, purpose := range purposes {
		ids = append(ids, purpose.ID())
	}

	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			t.Parallel()

			svc, st := newLimitedPrincipalStore(t)
			h := newAuditedPrincipalHandler(t, svc, st)

			var group groupDoc
			mustCall(t, h, apiCall{http.MethodPost, "/api/server/groups", `{"name":"ops"}`, http.StatusCreated}, &group)

			var body denialBody
			mustCall(t, h, apiCall{
				http.MethodPost, "/api/server/groups/" + group.ID + "/members",
				`{"principalID":"` + id + `"}`, http.StatusBadRequest,
			}, &body)

			if body.ErrorCode != errcode.PrincipalReservedSubject {
				t.Fatalf("error code = %q, want %q", body.ErrorCode, errcode.PrincipalReservedSubject)
			}

			listing, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
			if err != nil {
				t.Fatalf("list server entries: %v", err)
			}

			object := principal.MemberRef(group.ID, id)
			counts := countMemberOutcomes(t, listing.Entries, object)

			failures, denied, successes := counts[audit.OutcomeFailure], counts[audit.OutcomeDenied], counts[audit.OutcomeSuccess]
			if failures != 0 || successes != 0 || denied != 1 {
				t.Fatalf("entries on %s: %d failure, %d denied, %d success; want 1 denied only",
					object, failures, denied, successes)
			}

			var members memberListDoc
			mustCall(t, h, apiCall{
				http.MethodGet, "/api/server/groups/" + group.ID + "/members", "", http.StatusOK,
			}, &members)

			if len(members.Members) != 0 {
				t.Fatalf("members = %d, want 0", len(members.Members))
			}
		})
	}
}
