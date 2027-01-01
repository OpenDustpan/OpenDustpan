package pulumi_test

import (
	"encoding/base64"
	"net/http"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/limittest"
	"opendustpan.org/opendustpan/pkg/identity"
)

// hidingAuthorizer returns an authorizer whose grants allow everything, under a limit
// that hides each stack whose name starts with one of hidden, and that cannot answer for
// the stack broken.
//
//nolint:ireturn // The handler under test takes the port identity.Authorizer.
func hidingAuthorizer(t *testing.T, broken string, hidden ...string) identity.Authorizer {
	t.Helper()

	return limittest.Authorizer(t, selectiveAuthorizer{deny: map[identity.Action]bool{}}, limittest.Limit{
		InHidden: func(unit identity.Object) bool {
			_, name, _ := strings.Cut(unit.UnitName(), "/")

			return slices.ContainsFunc(hidden, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
		},
		Policy: limittest.HideCollection(
			"unit:read",
		),
		Broken:  broken,
		Purged:  "",
		Actions: []string{"unit:read", "namespace:read"},
	})
}

// TestListStacksHidesALimitedStack proves that no page and no token names a stack whose
// read an access limit forbids, and that the pages stay full: s0000 to s0599 are more
// than one page of hidden stacks, and s1100 is the last stack of a page with no limit.
func TestListStacksHidesALimitedStack(t *testing.T) {
	t.Parallel()

	authz := hidingAuthorizer(t, "", "s00", "s01", "s02", "s03", "s04", "s05", "s1100")
	handler := manyStacks(t, 1201, authz, "acme")

	for _, target := range []string{"/api/user/stacks?organization=acme", "/api/user/stacks?x=1"} {
		keys, sizes := walkStacks(t, handler, target)
		if !slices.Equal(sizes, []int{500, 100}) {
			t.Errorf("%s: page sizes = %v, want [500 100]", target, sizes)
		}

		if !slices.IsSorted(keys) || len(slices.Compact(slices.Clone(keys))) != len(keys) {
			t.Errorf("%s: stacks are not each once in key order", target)
		}

		for _, k := range keys {
			if strings.Contains(k, "/s0") && k[len(k)-4:] < "0600" || strings.HasSuffix(k, "/s1100") {
				t.Errorf("%s names the hidden stack %s", target, k)
			}
		}
	}
}

// TestListStacksTokenNamesNoHiddenStack proves that the token of a page names the last
// stack that the page shows, also when the stacks after it are hidden, and that a list
// whose later stacks are all hidden has no token.
func TestListStacksTokenNamesNoHiddenStack(t *testing.T) {
	t.Parallel()

	const target = "/api/user/stacks?organization=acme&project=p0"

	// The project p0 holds s0000, s0003 and so on: 500 of them before s1500.
	for _, tc := range []struct {
		name   string
		hidden []string
		token  bool
	}{
		{"a later page exists", []string{"s1500"}, true},
		{"each later stack is hidden", []string{"s15"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			handler := manyStacks(t, 1521, hidingAuthorizer(t, "", tc.hidden...), "acme")

			page := readStackPage(t, handler, target)
			if len(page.Stacks) != 500 || (page.ContinuationToken != nil) != tc.token {
				t.Fatalf("page of %d stacks, token %v, want 500 and a token = %t",
					len(page.Stacks), page.ContinuationToken, tc.token)
			}

			if !tc.token {
				return
			}

			raw, err := base64.RawURLEncoding.DecodeString(*page.ContinuationToken)
			if err != nil {
				t.Fatalf("decode the token: %v", err)
			}

			if last := page.Stacks[499].StackName; !strings.Contains(string(raw), `"s":"`+last+`"`) {
				t.Errorf("token = %s, want the last shown stack %s", raw, last)
			}
		})
	}
}

// TestListStacksFailsClosedOnUnreadableLimits proves that the list answers an error and
// no stack when the server cannot ask the limits for one stack.
func TestListStacksFailsClosedOnUnreadableLimits(t *testing.T) {
	t.Parallel()

	handler := manyStacks(t, 3, hidingAuthorizer(t, "pulumi:acme/p2/s0002"), "acme")

	for _, target := range []string{"/api/user/stacks?organization=acme", "/api/user/stacks?x=1"} {
		rec := get(t, handler, target)
		if body := rec.Body.String(); rec.Code < http.StatusBadRequest || strings.Contains(body, "s000") ||
			strings.Contains(body, "canary") {
			t.Errorf("%s = %d %s, want an error with no stack and no cause", target, rec.Code, body)
		}
	}
}
