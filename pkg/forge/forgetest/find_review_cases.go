package forgetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/forge"
)

// writeBackOf returns the request for the commit of the write-back job on its
// new branch from base.
func writeBackOf(base, job string) forge.CommitRequest {
	req := commitOn("dustpan/"+job, base, job, writeFile("w-"+job+".txt", "x\n"))
	req.NewBranch = true

	return req
}

// anyWriteBack is the delivery of the job on its branch, for a call that must
// fail before the forge checks a proof.
func anyWriteBack(job string) forge.Delivery { return forge.DeliveryOf(writeBackOf(anyBase, job)) }

// delivered makes the commit of the write-back job and opens its review
// request into main.
func delivered(t *testing.T, h Harness, job string) (forge.Commit, forge.CommitRequest, forge.Review) {
	t.Helper()

	req := writeBackOf(mainHead(t, h).ID, job)

	c, err := h.Forge.Commit(t.Context(), h.Repo, req)
	if err != nil {
		t.Fatalf("Commit = %v", err)
	}

	got, err := h.Forge.OpenReview(t.Context(), h.Repo, reviewOn(req.Branch, "main"))
	if err != nil {
		t.Fatalf("OpenReview = %v", err)
	}

	return c, req, got
}

// findReview calls FindReview and fails the test unless it gives want.
func findReview(t *testing.T, h Harness, branch, wantID string, wantState forge.ReviewState) {
	t.Helper()

	got, own, err := h.Forge.FindReview(t.Context(), h.Repo, branch, "main")
	if err != nil || !own || got.ID != wantID || got.State != wantState || got.Branch != branch || got.FromFork() {
		t.Fatalf("FindReview(%s) = %+v, %v; want the review request %s in the state %s",
			branch, got, err, wantID, wantState)
	}
}

func caseFindReviewStates(t *testing.T, h Harness) {
	t.Helper()

	ctx := t.Context()

	merged := openReview(t, h, "dustpan/j-30")
	findReview(t, h, "dustpan/j-30", merged.ID, forge.ReviewOpen)

	if err := h.Fixture.Merge(ctx, merged.ID); err != nil {
		t.Fatalf("merge: %v", err)
	}

	findReview(t, h, "dustpan/j-30", merged.ID, forge.ReviewMerged)

	closed := openReview(t, h, "dustpan/j-31")
	if err := h.Fixture.Close(ctx, closed.ID); err != nil {
		t.Fatalf("close: %v", err)
	}

	findReview(t, h, "dustpan/j-31", closed.ID, forge.ReviewClosed)

	// The review requests of the other branches do not change the answer.
	findReview(t, h, "dustpan/j-30", merged.ID, forge.ReviewMerged)
}

func caseFindReviewOrder(t *testing.T, h Harness) {
	t.Helper()

	ctx := t.Context()
	first := openReview(t, h, "dustpan/j-32")

	if err := h.Fixture.Branch(ctx, "release"); err != nil {
		t.Fatalf("branch: %v", err)
	}

	second, err := h.Forge.OpenReview(ctx, h.Repo, reviewOn("dustpan/j-32", "release"))
	if err != nil {
		t.Fatalf("OpenReview = %v", err)
	}

	// Two that are open: the one into the target, and not the newest one.
	findReview(t, h, "dustpan/j-32", first.ID, forge.ReviewOpen)

	if err := h.Fixture.Merge(ctx, first.ID); err != nil {
		t.Fatalf("merge: %v", err)
	}

	// The one into the target that merged, and not the open one of a person into
	// another branch.
	findReview(t, h, "dustpan/j-32", first.ID, forge.ReviewMerged)

	if got, _, err := h.Forge.FindReview(ctx, h.Repo, "dustpan/j-32", "release"); err != nil || got.ID != second.ID {
		t.Fatalf("FindReview into release = %+v, %v; want %s", got, err, second.ID)
	}
}

func caseFindReviewNewest(t *testing.T, h Harness) {
	t.Helper()

	ctx := t.Context()

	closed := openReview(t, h, "dustpan/j-38")
	if err := h.Fixture.Close(ctx, closed.ID); err != nil {
		t.Fatalf("close: %v", err)
	}

	again, err := h.Forge.OpenReview(ctx, h.Repo, reviewOn("dustpan/j-38", "main"))
	if err != nil {
		t.Fatalf("OpenReview = %v", err)
	}

	// The open one, and the newest one after its close.
	findReview(t, h, "dustpan/j-38", again.ID, forge.ReviewOpen)

	if err := h.Fixture.Close(ctx, again.ID); err != nil {
		t.Fatalf("close: %v", err)
	}

	findReview(t, h, "dustpan/j-38", again.ID, forge.ReviewClosed)
}

// caseFindReviewOfAPerson closes the review request of the write-back, and opens
// one from its branch as a person.
func caseFindReviewOfAPerson(t *testing.T, h Harness) {
	t.Helper()

	ctx := t.Context()

	closed := openReview(t, h, "dustpan/j-39")
	if err := h.Fixture.Close(ctx, closed.ID); err != nil {
		t.Fatalf("close: %v", err)
	}

	id, err := h.Fixture.PersonReview(ctx, "dustpan/j-39", "main")
	if err != nil {
		t.Fatalf("PersonReview = %v", err)
	}

	got, own, err := h.Forge.FindReview(ctx, h.Repo, "dustpan/j-39", "main")
	if err != nil || got.ID != id || own {
		t.Fatalf("FindReview = %+v, %v; want %s, which is not the own one", got, err, id)
	}

	if closeErr := h.Forge.CloseReview(ctx, h.Repo, id); !errors.Is(closeErr, forge.ErrRefused) {
		t.Fatalf("CloseReview = %v, want ErrRefused", closeErr)
	}

	if still, readErr := h.Forge.ReadReview(ctx, h.Repo, id); readErr != nil || still.State != forge.ReviewOpen {
		t.Fatalf("ReadReview = %+v, %v; want an open one", still, readErr)
	}
}

func caseFindReviewNone(t *testing.T, h Harness) {
	t.Helper()

	ctx := t.Context()
	pushBranch(t, h, "dustpan/j-33")

	if _, err := h.Fixture.ForkReview(ctx, "dustpan/j-33", "main"); err != nil {
		t.Fatalf("fork review: %v", err)
	}

	for _, branch := range []string{"dustpan/j-33", "dustpan/no-such-branch"} {
		got, _, err := h.Forge.FindReview(ctx, h.Repo, branch, "main")
		if !errors.Is(err, forge.ErrNotFound) || got.ID != "" {
			t.Errorf("FindReview(%s) = %+v, %v; want ErrNotFound", branch, got, err)
		}
	}
}

func caseFindReviewInvalid(t *testing.T, h Harness) {
	t.Helper()

	ctx := t.Context()
	before := callCount(ctx, t, h)

	for _, branch := range []string{
		"", "main", "dustpan", "dustpan/", "dustpan/../main", "dustpan/a b", "dustpan/a\nb", "Dustpan/j-1",
		"dustpan/a:b", "refs/heads/dustpan/j-1",
	} {
		if _, _, err := h.Forge.FindReview(ctx, h.Repo, branch, "main"); !errors.Is(err, forge.ErrInvalid) {
			t.Errorf("FindReview(%q) = %v, want ErrInvalid", branch, err)
		}
	}

	for _, target := range []string{"", "../main", "a b", "main\n"} {
		if _, _, err := h.Forge.FindReview(ctx, h.Repo, "dustpan/j-1", target); !errors.Is(err, forge.ErrInvalid) {
			t.Errorf("FindReview into %q = %v, want ErrInvalid", target, err)
		}
	}

	if after := callCount(ctx, t, h); after != before {
		t.Fatalf("an invalid branch made %d calls to the forge, want none", after-before)
	}
}

func caseFindReviewCommit(t *testing.T, h Harness) {
	t.Helper()

	ctx := t.Context()
	c, req, review := delivered(t, h, "j-34")

	find := func(name string) {
		t.Helper()

		got, err := h.Forge.FindReviewCommit(ctx, h.Repo, review.ID, forge.DeliveryOf(req), time.Unix(0, 0))
		if problem := judgeFind(got, err, c.ID, nil); problem != "" {
			t.Errorf("%s: %s", name, problem)
		}
	}

	find("open")

	if err := h.Fixture.Merge(ctx, review.ID); err != nil {
		t.Fatalf("merge: %v", err)
	}

	find("merged")

	// The forge can delete the branch after a merge.
	if err := h.Forge.DeleteBranch(ctx, h.Repo, req.Branch, c.ID); err != nil {
		t.Fatalf("DeleteBranch = %v", err)
	}

	find("merged and the branch is gone")
}

func caseFindReviewCommitChecks(t *testing.T, h Harness) {
	t.Helper()

	ctx := t.Context()
	c, req, review := delivered(t, h, "j-35")
	_, other, _ := delivered(t, h, "j-36")

	forkID, err := h.Fixture.ForkReview(ctx, req.Branch, "main")
	if err != nil {
		t.Fatalf("fork review: %v", err)
	}

	otherChanges, otherBase := forge.DeliveryOf(req), forge.DeliveryOf(req)
	otherChanges.Changes = anyWriteBack("j-1").Changes
	otherBase.Base = anyBase
	noCommit := forge.DeliveryOf(req)
	noCommit.Trailer = jobTrailer("j-37")

	for _, tt := range []struct {
		name string
		id   string
		d    forge.Delivery
		want error
	}{
		{"the review request of a fork", forkID, forge.DeliveryOf(req), forge.ErrRefused},
		{"the review request of another job", review.ID, forge.DeliveryOf(other), forge.ErrRefused},
		{"other changes", review.ID, otherChanges, forge.ErrUntrustedCommit},
		{"another base commit", review.ID, otherBase, forge.ErrUntrustedCommit},
		{"no commit with the trailer", review.ID, noCommit, forge.ErrNotFound},
		{"no review request", "99999", forge.DeliveryOf(req), forge.ErrNotFound},
		{"a delivery with no trailer", review.ID, forge.Delivery{
			Trailer: "", Base: req.Base, Branch: req.Branch, Changes: otherChanges.Changes,
		}, forge.ErrInvalid},
	} {
		got, findErr := h.Forge.FindReviewCommit(ctx, h.Repo, tt.id, tt.d, time.Unix(0, 0))
		if problem := judgeFind(got, findErr, "", tt.want); problem != "" {
			t.Errorf("%s: %s", tt.name, problem)
		}
	}

	late, err := h.Forge.FindReviewCommit(ctx, h.Repo, review.ID, forge.DeliveryOf(req), c.Time.Add(time.Hour))
	if problem := judgeFind(late, err, "", forge.ErrNotFound); problem != "" {
		t.Errorf("a search from an hour after the commit: %s", problem)
	}

	// A person who pushes to the branch with the trailer is not the connection.
	_, err = h.Fixture.PushAs(ctx, req.Branch, map[string][]byte{"p.txt": []byte("x\n")}, req.Message,
		Origin{Author: PartyOther, Committer: PartyOther, Verified: false})
	if err != nil {
		t.Fatalf("PushAs = %v", err)
	}

	got, err := h.Forge.FindReviewCommit(ctx, h.Repo, review.ID, forge.DeliveryOf(req), time.Unix(0, 0))
	if problem := judgeFind(got, err, "", forge.ErrUntrustedCommit); problem != "" {
		t.Errorf("a pushed commit: %s", problem)
	}
}
