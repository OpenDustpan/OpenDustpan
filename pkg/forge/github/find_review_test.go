package github_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/forge"
)

// commitsPath is the call that lists the commits of a repository.
const commitsPath = "GET /repos/acme/infra/commits"

// reviewDelivery is a delivery on the branch of pullJSON.
func reviewDelivery() forge.Delivery {
	return forge.Delivery{Trailer: "Dustpan-Job: j-1", Base: baseSHA, Branch: "dustpan/j-1", Changes: rawChanges}
}

// listedPull is listItem on the branch of pullJSON, with a state.
func listedPull(number any, state string) map[string]any {
	item := listItem(0, "dustpan/j-1", "main", 900)
	item["number"], item["state"], item["merged_at"] = number, state, nil

	return item
}

// with returns item with the field key set to value.
func with(item map[string]any, key string, value any) map[string]any {
	item[key] = value

	return item
}

func mergedPull(number int) map[string]any {
	return with(listedPull(number, "closed"), "merged_at", "2026-01-01T00:00:00Z")
}

func intoRelease(number int) map[string]any {
	return with(listItem(number, "dustpan/j-1", "release", 900), "state", "open")
}

// TestFindReviewOfAnotherAccount checks which pull request is the own one of the
// connection, and that an account that the host does not name fails.
func TestFindReviewOfAnotherAccount(t *testing.T) {
	t.Parallel()

	by := func(id int, login string) hostAnswer {
		return okAnswer(pullWith(func(p map[string]any) { p["user"] = map[string]any{"id": id, "login": login} }))
	}

	for name, tt := range map[string]struct {
		pull, account hostAnswer
		own           bool
		want          error
	}{
		"a person":                  {by(56, "al"), okAnswer(map[string]any{"id": 55, "login": "dustpan[bot]"}), false, nil},
		"another ID, same login":    {by(56, "dustpan[bot]"), okAnswer(map[string]any{"id": 55, "login": "dustpan[bot]"}), false, nil},
		"same ID, changed login":    {by(55, "new"), okAnswer(map[string]any{"id": 55, "login": "dustpan[bot]"}), true, nil},
		"no answer for the account": {by(55, "dustpan[bot]"), statusAnswer(http.StatusBadGateway, ""), false, forge.ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := cannedForge(t, map[string]hostAnswer{
				listPath: okAnswer(
					[]any{listedPull(7, "open")},
				),
				pullPath:                  tt.pull,
				"GET /users/dustpan[bot]": tt.account,
			})

			got, own, err := f.FindReview(t.Context(), "acme/infra", "dustpan/j-1", "main")
			if !errors.Is(err, tt.want) && (tt.want != nil || err != nil) || own != tt.own {
				t.Fatalf("FindReview = %+v, %v, %v; want own %v, %v", got, own, err, tt.own, tt.want)
			}
		})
	}
}

// TestFindReviewReadsTheList gives FindReview lists that the host can answer,
// and checks which pull request it reads, or that it reads none. The pull
// request 7 exists only.
func TestFindReviewReadsTheList(t *testing.T) {
	t.Parallel()

	full := make([]any, 0, 21)
	for i := range 20 {
		full = append(full, listItem(i+1, "dustpan/j-9", "main", 900))
	}

	tests := []struct {
		name string
		list hostAnswer
		want error
	}{
		{"the open one before a newer one", okAnswer([]any{listedPull(9, "closed"), listedPull(7, "open")}), nil},
		{
			"the open one before a newer one, in the other order",
			okAnswer([]any{listedPull(7, "open"), listedPull(9, "closed")}),
			nil,
		},
		{
			"the newest one that is closed",
			okAnswer([]any{listedPull(3, "closed"), listedPull(7, "closed"), listedPull(5, "closed")}),
			nil,
		},
		{"another target", okAnswer([]any{listItem(7, "dustpan/j-1", "release", 900)}), nil},
		{"the target before an open one", okAnswer([]any{listedPull(7, "closed"), intoRelease(9)}), nil},
		{"the merged one before an open one", okAnswer([]any{listedPull(9, "open"), mergedPull(7)}), nil},
		{
			"the target before a merged one",
			okAnswer([]any{listedPull(7, "open"), with(mergedPull(9), "base", intoRelease(9)["base"])}),
			nil,
		},
		{
			"items of a fork and of another branch",
			okAnswer(
				[]any{
					listItem(9, "dustpan/j-1", "main", 901),
					listItem(8, "dustpan/j-9", "main", 900),
					listedPull(7, "closed"),
				},
			),
			nil,
		},
		{"an empty list", okAnswer([]any{}), forge.ErrNotFound},
		{"only a fork", okAnswer([]any{listItem(9, "dustpan/j-1", "main", 901)}), forge.ErrNotFound},
		{"a full page of other branches", okAnswer(full), forge.ErrUnavailable},
		{"a full page with a match", okAnswer(append(full[1:20:20], listedPull(7, "closed"))), forge.ErrUnavailable},
		{"more items than the page has", okAnswer(append(full, listedPull(7, "open"))), forge.ErrUnavailable},
		{
			"an item with no number",
			okAnswer([]any{listedPull(nil, "open"), listedPull(7, "open")}),
			forge.ErrUnavailable,
		},
		{"a negative number", okAnswer([]any{listedPull(-7, "open")}), forge.ErrUnavailable},
		{"a number that is text", okAnswer([]any{listedPull("7/../8", "open")}), forge.ErrUnavailable},
		{"no list", okAnswer(map[string]any{}), forge.ErrUnavailable},
		{"an item that is no object", okAnswer([]any{"7"}), forge.ErrUnavailable},
		{
			"an answer above the size limit",
			okAnswer([]any{with(listedPull(7, "open"), "title", strings.Repeat("x", 1<<20))}),
			forge.ErrUnavailable,
		},
		{"a missing repository", statusAnswer(http.StatusNotFound, ""), forge.ErrNotFound},
		{"a host that fails", statusAnswer(http.StatusBadGateway, ""), forge.ErrUnavailable},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := cannedForge(t, map[string]hostAnswer{listPath: tt.list, pullPath: okAnswer(pullJSON())})

			got, _, err := f.FindReview(t.Context(), "acme/infra", "dustpan/j-1", "main")
			if !errors.Is(err, tt.want) || (tt.want == nil) != (got.ID == "7") {
				t.Fatalf("FindReview = %+v, %v; calls %v; want the error %v", got, err, f.calls(), tt.want)
			}
		})
	}
}

// otherPulls are answers for the pull request 7 that are not the review
// request of the branch dustpan/j-1 in the repository.
func otherPulls() map[string]map[string]any {
	return map[string]map[string]any{
		"another branch": pullWith(func(p map[string]any) { pullEnd(p, "head")["ref"] = "dustpan/j-9" }),
		"a fork": pullWith(func(p map[string]any) {
			pullEnd(p, "head")["repo"] = map[string]any{"id": 901}
		}),
	}
}

// TestFindReviewChecksThePullRequest gives a good list and a pull request that
// is another one.
func TestFindReviewChecksThePullRequest(t *testing.T) {
	t.Parallel()

	for name, pull := range otherPulls() {
		f := cannedForge(t, map[string]hostAnswer{
			listPath: okAnswer([]any{listedPull(7, "open")}), pullPath: okAnswer(pull),
		})

		got, _, err := f.FindReview(t.Context(), "acme/infra", "dustpan/j-1", "main")
		if !errors.Is(err, forge.ErrUnavailable) || got.ID != "" {
			t.Errorf("%s: FindReview = %+v, %v; want ErrUnavailable", name, got, err)
		}
	}
}

// TestFindReviewComparesNumbers checks the query of the list, that 10 is newer than 9, and that a pull
// request of the list that the host then does not show is not a branch without a
// review request.
func TestFindReviewComparesNumbers(t *testing.T) {
	t.Parallel()

	f := cannedForge(t, map[string]hostAnswer{
		listPath + "?state=all&sort=created&direction=desc&per_page=20&head=acme%3Adustpan%2Fj-1": okAnswer(
			[]any{listedPull(9, "closed"), listedPull(10, "closed")},
		),
		"GET /repos/acme/infra/pulls/10": statusAnswer(http.StatusNotFound, ""),
	})

	_, _, err := f.FindReview(t.Context(), "acme/infra", "dustpan/j-1", "main")
	if !errors.Is(err, forge.ErrUnavailable) {
		t.Fatalf("FindReview = %v, want ErrUnavailable after the read of number 10", err)
	}

	calls := strings.Join(f.calls(), "\n")
	if !strings.Contains(calls, "/pulls/10") {
		t.Fatalf("calls = %s, want a read of number 10", calls)
	}
}

// TestFindReviewCommitReadsNoOtherHistory checks that a pull request of another
// branch or of a fork stops the search before it reads a commit.
func TestFindReviewCommitReadsNoOtherHistory(t *testing.T) {
	t.Parallel()

	for name, pull := range otherPulls() {
		f := cannedForge(t, map[string]hostAnswer{pullPath: okAnswer(pull), commitsPath: okAnswer([]any{})})

		_, err := f.FindReviewCommit(t.Context(), "acme/infra", "7", reviewDelivery(), time.Unix(0, 0))
		if !errors.Is(err, forge.ErrRefused) || len(f.calls()) != 1 {
			t.Errorf(
				"%s: FindReviewCommit = %v with the calls %v; want ErrRefused after one call",
				name,
				err,
				f.calls(),
			)
		}
	}
}
