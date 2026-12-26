package server_test

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
)

type ownershipPageDoc struct {
	OwnershipRules []ownershipDoc `json:"ownershipRules"`
	NextPageToken  *string        `json:"nextPageToken"`
}

// ownershipPageURL returns the URL of one page of the rules at base.
func ownershipPageURL(base, size, token string) string {
	return base + "/ownership-rules?" + url.Values{"pageSize": {size}, "pageToken": {token}}.Encode()
}

// TestOwnershipRulePages follows the pages of the rules of each scope level. The
// pages hold each rule one time, in the order of the IDs.
func TestOwnershipRulePages(t *testing.T) {
	t.Parallel()

	// A dash sorts before a digit and before a letter.
	want := []string{"a", "a-b", "a1", "ab", "b"}

	for level, base := range pathSetScopeURLs() {
		t.Run(level, func(t *testing.T) {
			t.Parallel()

			_, h := newGateHandler(t, adminGatesAndInstallation())

			for _, id := range []string{"ab", "b", "a1", "a", "a-b"} {
				wantStatus(t, serveGate(t, h, gateCall{http.MethodPut, base + "/ownership-rules/" + id, ownersDoc, ""}),
					http.StatusOK)
			}

			for size, pages := range map[string]int{"": 1, "256": 1, "5": 1, "4": 2, "2": 3, "1": 5} {
				got, count := readOwnershipPages(t, h, base, size)
				if !slices.Equal(got, want) || count != pages {
					t.Errorf("page size %q gives %v on %d pages, want %v on %d pages", size, got, count, want, pages)
				}
			}
		})
	}
}

// readOwnershipPages returns the IDs of each page at base and the number of pages.
func readOwnershipPages(t *testing.T, h http.Handler, base, size string) ([]string, int) {
	t.Helper()

	var ids []string

	token := ""

	for page := 1; page <= 10; page++ {
		rec := serveGate(t, h, gateCall{http.MethodGet, ownershipPageURL(base, size, token), "", ""})
		wantStatus(t, rec, http.StatusOK)

		var doc ownershipPageDoc

		decodeGateJSON(t, rec, &doc)

		for i := range doc.OwnershipRules {
			ids = append(ids, doc.OwnershipRules[i].ID)
		}

		if doc.NextPageToken == nil {
			t.Fatalf("page %d has no nextPageToken: %s", page, rec.Body.String())
		}

		token = *doc.NextPageToken
		if token == "" {
			return ids, page
		}
	}

	t.Fatalf("the list does not end: %v", ids)

	return nil, 0
}

// TestOwnershipRulePageAfterADelete proves that a page goes on after the rule of
// its token when that rule is gone.
func TestOwnershipRulePageAfterADelete(t *testing.T) {
	t.Parallel()

	_, h := newGateHandler(t, adminGatesAndInstallation())
	base := pathSetScopeURLs()["namespace"]

	for _, id := range []string{"a", "b", "c"} {
		wantStatus(t, serveGate(t, h, gateCall{http.MethodPut, base + "/ownership-rules/" + id, ownersDoc, ""}),
			http.StatusOK)
	}

	var first, second ownershipPageDoc

	decodeGateJSON(t, serveGate(t, h, gateCall{http.MethodGet, ownershipPageURL(base, "2", ""), "", ""}), &first)
	wantStatus(t, serveGate(t, h, gateCall{http.MethodDelete, base + "/ownership-rules/b", "", `"1"`}),
		http.StatusNoContent)
	decodeGateJSON(t, serveGate(t, h,
		gateCall{http.MethodGet, ownershipPageURL(base, "2", *first.NextPageToken), "", ""}), &second)

	if len(second.OwnershipRules) != 1 || second.OwnershipRules[0].ID != "c" || *second.NextPageToken != "" {
		t.Errorf("second page = %+v, want the rule c only", second)
	}
}

// TestOwnershipRulePageRefusals sends the page queries that the route refuses.
func TestOwnershipRulePageRefusals(t *testing.T) {
	t.Parallel()

	_, h := newGateHandler(t, adminGatesAndInstallation())
	scopes := pathSetScopeURLs()
	base := scopes["namespace"]

	for _, id := range []string{"a", "b"} {
		wantStatus(t, serveGate(t, h, gateCall{http.MethodPut, base + "/ownership-rules/" + id, ownersDoc, ""}),
			http.StatusOK)
	}

	var first ownershipPageDoc

	decodeGateJSON(t, serveGate(t, h, gateCall{http.MethodGet, ownershipPageURL(base, "1", ""), "", ""}), &first)

	token := *first.NextPageToken

	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatalf("decode the token: %v", err)
	}

	forged := func(from, to string) string {
		text := string(raw)
		changed := replaceOnce(t, text, from, to)

		return ownershipPageURL(base, "1", base64.RawURLEncoding.EncodeToString([]byte(changed)))
	}

	list := base + "/ownership-rules"

	for name, target := range map[string]string{
		"size of zero":               ownershipPageURL(base, "0", ""),
		"negative size":              ownershipPageURL(base, "-1", ""),
		"size over the maximum":      ownershipPageURL(base, "257", ""),
		"size that is no number":     ownershipPageURL(base, "ten", ""),
		"size that overflows":        ownershipPageURL(base, "99999999999999999999", ""),
		"token that is no token":     ownershipPageURL(base, "1", "x"),
		"token of another scope":     ownershipPageURL(scopes["collection"], "1", token),
		"token with an extra member": forged(`{"a"`, `{"z":1,"a"`),
		"token with no ID":           forged(`"a":"a"`, `"a":""`),
		"token with a bad ID":        forged(`"a":"a"`, `"a":"../A"`),
		"two sizes":                  list + "?pageSize=1&pageSize=2",
		"two tokens":                 list + "?pageToken=&pageToken=" + token,
		"another name":               list + "?cursor=a",
		"a pair that is not valid":   list + "?pageSize=1&x=%zz",
	} {
		rec := serveGate(t, h, gateCall{http.MethodGet, target, "", ""})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400: %s", name, rec.Code, rec.Body.String())

			continue
		}

		wantCode(t, rec, errcode.RequestInvalidQuery)
	}
}

// replaceOnce returns text with from replaced by to, and fails when text does
// not hold from.
func replaceOnce(t *testing.T, text, from, to string) string {
	t.Helper()

	out := strings.Replace(text, from, to, 1)
	if out == text {
		t.Fatalf("%q does not hold %q", text, from)
	}

	return out
}
