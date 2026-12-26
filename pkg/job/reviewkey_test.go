package job_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

func TestWatchedJob(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 26, 12, 0, 59, 0, time.UTC)

	for key, want := range map[string]job.ID{
		job.FollowUpKey("job-7", job.KindReviewWatch): "job-7",
		job.CatchUpKey("job-7", at):                   "job-7",
		job.FollowUpKey("job-7", job.KindAbandon):     "",
		"job-7/job.review-watch123":                   "",
		"job-7/job.review-watch/":                     "",
		"job-7/job.review-watch/-1":                   "",
		"job-7/job.review-watch/1/2":                  "",
		"job-7/job.review-watch/now":                  "",
		"/job.review-watch":                           "",
		"":                                            "",
	} {
		if got, ok := job.WatchedJob(key); got != want || ok != (want != "") {
			t.Errorf("WatchedJob(%q) = %q, %t; want %q", key, got, ok, want)
		}
	}

	// The servers that start in one minute share a read, and a later start reads again.
	if job.CatchUpKey("job-7", at) != job.CatchUpKey("job-7", at.Add(-59*time.Second)) ||
		job.CatchUpKey("job-7", at) == job.CatchUpKey("job-7", at.Add(time.Second)) {
		t.Error("CatchUpKey does not change with each minute")
	}
}
