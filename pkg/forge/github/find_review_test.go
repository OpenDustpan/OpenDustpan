package github_test

import (
	"errors"
	"net/http"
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
	item["number"], item["state"] = number, state

	return item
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
		{"more items than the page has", okAnswer(append(full, listedPull(7, "open"))), forge.ErrUnavailable},
		{
			"an item with no number",
			okAnswer([]any{listedPull(nil, "open"), listedPull(7, "open")}),
			forge.ErrUnavailable,
		},
		{"a negative number", okAnswer([]any{listedPull(-7, "open")}), forge.ErrUnavailable},
		{"a number that is text", okAnswer([]any{listedPull("7/../8", "open")}), forge.ErrUnavailable},
		{"no list", okAnswer(map[string]any{}), forge.ErrUnavailable},
		{"a missing repository", statusAnswer(http.StatusNotFound, ""), forge.ErrNotFound},
		{"a host that fails", statusAnswer(http.StatusBadGateway, ""), forge.ErrUnavailable},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := cannedForge(t, map[string]hostAnswer{listPath: tt.list, pullPath: okAnswer(pullJSON())})

			got, err := f.FindReview(t.Context(), "acme/infra", "dustpan/j-1")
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

		got, err := f.FindReview(t.Context(), "acme/infra", "dustpan/j-1")
		if !errors.Is(err, forge.ErrUnavailable) || got.ID != "" {
			t.Errorf("%s: FindReview = %+v, %v; want ErrUnavailable", name, got, err)
		}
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
