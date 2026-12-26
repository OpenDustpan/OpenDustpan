package server

import (
	"net/http"
	"sort"
	"strconv"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/pagetoken"
	"opendustpan.org/opendustpan/pkg/gate"
)

// maxOwnershipPage is the default and the largest page of the ownership rules.
// A scope holds at most this number of rules, so a caller that sends no
// pageSize gets each rule in one answer.
const maxOwnershipPage = gate.MaxOwnershipRulesPerScope

// The refusals of the query of the list of ownership rules.
var (
	errOwnershipQuery = &codedError{
		status: http.StatusBadRequest, code: errcode.RequestInvalidQuery, args: nil,
		message: "invalid query: this route takes pageSize and pageToken, each one time",
	}
	errOwnershipPageSize = &codedError{
		status: http.StatusBadRequest,
		code:   errcode.RequestInvalidQuery,
		args:   nil,
		message: "invalid pageSize: send a number from 1 to " + strconv.Itoa(
			maxOwnershipPage,
		) + ", or send no pageSize",
	}
	errOwnershipPageToken = &codedError{
		status: http.StatusBadRequest, code: errcode.RequestInvalidQuery, args: nil,
		message: "invalid pageToken: send the nextPageToken of the page before, for the same scope",
	}
)

// ownershipPageWire is the opaque page token of the list of ownership rules.
type ownershipPageWire struct {
	// After is the ID of the last rule of the page before.
	After string `json:"a"`
	// Fingerprint is the digest of the scope of the list.
	Fingerprint string `json:"n"`
}

// ownershipPage is the page that a request asks for: at most size rules with an
// ID after the ID after.
type ownershipPage struct {
	after gate.ID
	size  int
}

// ownershipPageParams returns the query parameters of the list route.
func ownershipPageParams() []apidesc.QueryParam {
	return []apidesc.QueryParam{
		apidesc.IntegerParam("pageSize", "The largest number of rules on the page. The default and the maximum are "+
			strconv.Itoa(maxOwnershipPage)+"."),
		apidesc.StringParam("pageToken", "The nextPageToken of the page before, for the same scope."),
	}
}

// ownershipPageOf reads the page of the list of the rules of scope from r.
func ownershipPageOf(r *http.Request, scope gate.Scope) (ownershipPage, error) {
	q := queryOf(r)
	page := ownershipPage{after: "", size: maxOwnershipPage}

	if q.Err() != nil || len(q.Undeclared()) > 0 || len(q.All("pageSize")) > 1 || len(q.All("pageToken")) > 1 {
		return page, errOwnershipQuery
	}

	if raw := q.Get("pageSize"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxOwnershipPage {
			return page, errOwnershipPageSize
		}

		page.size = n
	}

	after, err := ownershipPageAfter(q.Get("pageToken"), scope)
	page.after = after

	return page, err
}

// ownershipPageAfter returns the ID that the page token raw holds for the list
// of scope. An empty token asks for the first page and gives the empty ID.
func ownershipPageAfter(raw string, scope gate.Scope) (gate.ID, error) {
	if raw == "" {
		return "", nil
	}

	var wire ownershipPageWire
	if err := pagetoken.Decode(raw, &wire); err != nil {
		return "", errOwnershipPageToken
	}

	// Defense in depth: the token only gives the place in a list that the route
	// already allowed. The two checks stay so that a token of another scope, or
	// one that a caller made, gives a refusal and not a wrong page.
	if !pagetoken.SameFingerprint(wire.Fingerprint, ownershipFingerprint(scope)) {
		return "", errOwnershipPageToken
	}

	after, err := gate.ParseID(wire.After)
	if err != nil {
		return "", errOwnershipPageToken
	}

	return after, nil
}

// ownershipFingerprint returns the digest of the list of the rules of scope.
func ownershipFingerprint(scope gate.Scope) string {
	return pagetoken.Fingerprint("ownership-rules=" + scope.Key())
}

// of returns the rules of the page from rules, which are ordered by ID, and the token of
// the next page, which is empty on the last page.
func (p ownershipPage) of(rules []gate.OwnershipRule, scope gate.Scope) ([]gate.OwnershipRule, string, error) {
	start := sort.Search(len(rules), func(i int) bool { return rules[i].ID > p.after })
	rest := rules[start:]

	if len(rest) <= p.size {
		return rest, "", nil
	}

	rest = rest[:p.size]

	token, err := pagetoken.Encode(ownershipPageWire{
		After: string(rest[len(rest)-1].ID), Fingerprint: ownershipFingerprint(scope),
	})
	if err != nil {
		return nil, "", err
	}

	return rest, token, nil
}
