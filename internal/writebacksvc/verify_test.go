package writebacksvc_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

const (
	verifyKey = jobID + "/job.verify/7"
	// applied is the commit of the state version.
	applied = "5555555555555555555555555555555555555555"
)

// newClosed returns a job that a person merged as a squash, and that a state version of
// the commit applied closed. The files of this commit have the values of the edits.
func newClosed(t *testing.T) *watched {
	t.Helper()

	w := newWatched(t)
	w.merge(heldText)
	w.files[applied] = map[string]string{file: heldText}
	w.job.State, w.job.Verification = job.StateSucceeded, job.VerificationPending
	w.job.Closed = &job.StateVersion{
		Unit: w.job.Spec.Unit, VersionID: "sv-1", Commit: applied, Job: "", At: w.now.Add(time.Hour), Final: true,
	}

	return w
}

// verify runs the operation job.verify after failures failed tries.
func (w *watched) verify(key string, failures int) error {
	w.t.Helper()

	return w.verifyWith(w.t.Context(), key, failures)
}

func (w *watched) verifyWith(ctx context.Context, key string, failures int) error {
	w.t.Helper()

	r, err := writebacksvc.NewReviews(w.reviewsConfig())
	if err != nil {
		w.t.Fatal(err)
	}

	var sc durable.StepContext

	sc.Operation.Key, sc.Operation.Failures = key, failures

	_, err = r.VerifyKind().Steps[0].Run(ctx, sc)

	return err
}

// wantVerdict checks the one result in the store and its audit entry.
func (w *watched) wantVerdict(state job.Verification, rule job.VerificationRule, reason string) {
	w.t.Helper()

	if len(w.verdicts) != 1 || len(w.written) != 1 {
		w.t.Fatalf("results = %+v with %d entries, want one of each", w.verdicts, len(w.written))
	}

	got := w.verdicts[0]
	if got.State != state || got.Note.Rule != rule || !strings.Contains(got.Note.Reason, reason) ||
		(got.Note.Reason == "") != (reason == "") {
		w.t.Errorf("result = %+v, want %s by %q with the reason %q", got, state, rule, reason)
	}

	e := w.written[0]
	if e.Validate() != nil || e.Outcome != audit.OutcomeSuccess || e.Subject != watcher ||
		!strings.Contains(e.Reason, string(rule)+reason) {
		w.t.Errorf("entry = %+v (%v), want the result in it", e, e.Validate())
	}
}

// TestVerifyRules has a case for each rule, and for the order of the rules.
func TestVerifyRules(t *testing.T) {
	t.Parallel()

	noEdits := func(w *watched) { w.files[applied] = map[string]string{file: mergedNone} }

	tests := map[string]struct {
		change func(w *watched)
		state  job.Verification
		rule   job.VerificationRule
		reason string
		calls  []string // of Compare and FindReview
	}{
		"the delivered commit": {
			func(w *watched) { w.contained = []string{made, merged} },
			job.VerificationVerified, job.RuleDeliveredCommit, "",
			[]string{"Compare"},
		},
		"a squash": {
			func(w *watched) { w.contained = []string{merged} },
			job.VerificationVerified, job.RuleMergeCommit, "",
			[]string{"Compare", "FindReview", "Compare"},
		},
		"a squash, and a later commit changed the value": {
			func(w *watched) { w.contained = []string{merged}; noEdits(w) },
			job.VerificationVerified, job.RuleMergeCommit, "",
			[]string{"Compare", "FindReview", "Compare"},
		},
		"a squash, and the Git host lost the delivered commit": {
			func(w *watched) {
				w.contained = []string{merged}
				w.fail["Compare"] = []error{forge.ErrNotFound}
			},
			job.VerificationVerified, job.RuleMergeCommit, "",
			[]string{"Compare", "FindReview", "Compare"},
		},
		"the values in the files": {
			func(*watched) {},
			job.VerificationVerified, job.RuleContent, "",
			[]string{"Compare", "FindReview", "Compare"},
		},
		"the values in the files, and two commits that are too far apart": {
			func(w *watched) { w.fail["Compare"] = []error{forge.ErrTooLarge, forge.ErrTooLarge} },
			job.VerificationVerified, job.RuleContent, "",
			[]string{"Compare", "FindReview", "Compare"},
		},
		"a review request that the Git host does not have": {
			func(w *watched) { w.reviews = nil },
			job.VerificationVerified, job.RuleContent, "",
			[]string{"Compare", "FindReview"},
		},
		"a merge into a different branch never counts": {
			func(w *watched) {
				w.contained = []string{merged}
				w.reviews[0].Target = "other"
				noEdits(w)
			},
			job.VerificationUnverified, "", "does not have the edits",
			[]string{"Compare", "FindReview"},
		},
		"a review request that did not merge never counts": {
			func(w *watched) {
				w.contained = []string{merged}
				w.reviews[0].State = forge.ReviewClosed
				noEdits(w)
			},
			job.VerificationUnverified, "", "does not have the edits",
			[]string{"Compare", "FindReview"},
		},
		"a direct push has no review request": {
			func(w *watched) {
				w.job.Delivery.Delivery = job.DeliveryDirectPush
				w.contained = []string{merged}
				noEdits(w)
			},
			job.VerificationUnverified, "", "does not have the edits",
			[]string{"Compare"},
		},
		"no rule": {
			noEdits,
			job.VerificationUnverified, "", "does not have the edits",
			[]string{"Compare", "FindReview", "Compare"},
		},
		"no values, and two commits that are too far apart": {
			func(w *watched) { noEdits(w); w.fail["Compare"] = []error{forge.ErrTooLarge} },
			job.VerificationUnknown, "", "cannot compare the commits",
			[]string{"Compare", "FindReview", "Compare"},
		},
		"no values, and a connection that cannot compare": {
			func(w *watched) { noEdits(w); w.fail["Compare"] = []error{forge.ErrUnsupported, forge.ErrUnsupported} },
			job.VerificationUnknown, "", "cannot compare the commits",
			[]string{"Compare", "FindReview", "Compare"},
		},
		"a commit that nobody pushed": {
			func(w *watched) {
				delete(w.files, applied)
				w.fail["Compare"] = []error{forge.ErrNotFound, forge.ErrNotFound}
			},
			job.VerificationUnverified, "", "does not have the commit",
			[]string{"Compare", "FindReview", "Compare"},
		},
		"a file that is too large": {
			func(w *watched) { w.fail["ReadFile"] = []error{forge.ErrTooLarge} },
			job.VerificationUnknown, "", "cannot read the files",
			[]string{"Compare", "FindReview", "Compare"},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newClosed(t)
			tt.change(w)

			if err := w.verify(verifyKey, 0); err != nil {
				t.Fatalf("verify = %v", err)
			}

			w.wantVerdict(tt.state, tt.rule, tt.reason)

			got := slices.DeleteFunc(slices.Clone(w.calls), func(c string) bool {
				return c != "Compare" && c != "FindReview"
			})
			if !slices.Equal(got, tt.calls) {
				t.Errorf("calls = %v, want %v", got, tt.calls)
			}
		})
	}
}

// TestVerifyChecksTheCommitOfTheState gives commits that a tool can report. None of them
// goes to the Git host.
func TestVerifyChecksTheCommitOfTheState(t *testing.T) {
	t.Parallel()

	for commit, reason := range map[string]string{
		"":                                  "names no commit",
		"5555555":                           "no full commit ID",
		"main":                              "no full commit ID",
		strings.ToUpper(merged[:39] + "a"):  "no full commit ID",
		"../../user/repos?x=" + merged[:21]: "no full commit ID",
		merged + "\n":                       "no full commit ID",
	} {
		w := newClosed(t)
		w.job.Closed.Commit = commit

		if err := w.verify(verifyKey, 0); err != nil {
			t.Fatalf("%q: verify = %v", commit, err)
		}

		w.wantVerdict(job.VerificationUnverified, "", reason)

		if w.opened || commit != "" && strings.Contains(w.verdicts[0].Note.Reason, commit) {
			t.Errorf("%q: opened %t, reason %q; want no call and no copy of the commit", commit, w.opened,
				w.verdicts[0].Note.Reason)
		}
	}
}

// TestVerifyWithNoAnswer tries again, and records at the last try that the server does
// not know. It never records unverified.
func TestVerifyWithNoAnswer(t *testing.T) {
	t.Parallel()

	gone := forge.Unavailable(0, "gone")

	for name, tt := range map[string]struct {
		change func(w *watched)
		class  string
	}{
		"the connection": {
			func(w *watched) { w.openErr = forge.ErrConnectionNotFound },
			"cannot open the Git host connection of the job: githost_connection_not_found",
		},
		"the first compare":  {func(w *watched) { w.fail["Compare"] = []error{gone} }, "githost_unavailable"},
		"the second compare": {func(w *watched) { w.fail["Compare"] = []error{nil, gone} }, "githost_unavailable"},
		"the review request": {func(w *watched) { w.fail["FindReview"] = []error{gone} }, "githost_unavailable"},
		"the file":           {func(w *watched) { w.fail["ReadFile"] = []error{gone} }, "githost_unavailable"},
		"a review request of a different repository": {func(w *watched) {
			w.contained = []string{merged}
			w.reviews[0].HeadRepoID = "octo-fork"
		}, "githost_unavailable"},
		"a merge with no commit": {func(w *watched) { w.reviews[0].MergeCommit = "" }, "githost_unavailable"},
		"a merge in the future": {func(w *watched) {
			w.reviews[0].MergedAt = w.now.AddDate(1, 0, 0)
		}, "githost_unavailable"},
		"a repository that the credential cannot see": {func(w *watched) {
			w.files, w.heads = nil, nil
			w.fail["Compare"] = []error{forge.ErrNotFound, forge.ErrNotFound}
		}, "githost_not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newClosed(t)
			tt.change(w)

			if err := w.verify(verifyKey, writebacksvc.CleanupAttempts-2); err == nil || len(w.verdicts) != 0 {
				t.Fatalf("verify = %v with %+v, want an error and no result", err, w.verdicts)
			}

			w = newClosed(t)
			tt.change(w)

			if err := w.verify(verifyKey, writebacksvc.CleanupAttempts-1); err != nil {
				t.Fatalf("the last try = %v", err)
			}

			w.wantVerdict(job.VerificationUnknown, "", tt.class)
		})
	}
}

// TestVerifyGuards has the cases in which the operation asks no Git host and records no
// result.
func TestVerifyGuards(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		key     string
		change  func(w *watched)
		want    error
		entries int
	}{
		"a key of a different operation": {watchKey, func(*watched) {}, job.ErrInvalid, 0},
		"a key with no job":              {"/job.verify/7", func(*watched) {}, job.ErrInvalid, 0},
		"maintenance": {verifyKey, func(w *watched) {
			w.readyErr = maintenance.ErrInMaintenance
		}, maintenance.ErrInMaintenance, 0},
		"a store that fails": {verifyKey, func(w *watched) { w.storeErr = errStore }, errStore, 0},
		"a job with a result": {verifyKey, func(w *watched) {
			w.job.Verification = job.VerificationVerified
		}, nil, 0},
		"a job that no state version closed": {verifyKey, func(w *watched) { w.job.Closed = nil }, nil, 0},
		"a job with no delivery":             {verifyKey, func(w *watched) { w.job.Delivery = nil }, nil, 0},
		"a job with no intent":               {verifyKey, func(w *watched) { w.job.Intent = nil }, nil, 0},
		"no permission":                      {verifyKey, func(w *watched) { w.authz = identity.ErrDenied }, nil, 1},
		"an authorizer that fails":           {verifyKey, func(w *watched) { w.authz = errStore }, errStore, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newClosed(t)
			tt.change(w)

			err := w.verify(tt.key, writebacksvc.CleanupAttempts-1)
			if !errors.Is(err, tt.want) {
				t.Errorf("verify = %v, want %v", err, tt.want)
			}

			if w.opened || len(w.verdicts) != 0 || len(w.written) != tt.entries {
				t.Errorf("opened %t, results %+v, entries %+v", w.opened, w.verdicts, w.written)
			}

			if tt.entries == 1 && w.written[0].Outcome != audit.OutcomeDenied {
				t.Errorf("entry = %+v, want a denial", w.written[0])
			}
		})
	}
}

// TestVerifyStopsWithTheServer proves that a server that stops on the last try records no
// result.
func TestVerifyStopsWithTheServer(t *testing.T) {
	t.Parallel()

	w := newClosed(t)
	w.fail["Compare"] = []error{context.Canceled}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := w.verifyWith(ctx, verifyKey, writebacksvc.CleanupAttempts-1); err == nil || len(w.verdicts) != 0 {
		t.Errorf("verify = %v with %+v, want an error and no result", err, w.verdicts)
	}
}

// TestVerifyAnswersAtOnce has the cases that another try cannot change.
func TestVerifyAnswersAtOnce(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		change func(w *watched)
		reason string
		opens  bool
	}{
		"a job with no base commit": {func(w *watched) {
			w.job.Spec.Location.Revision = "main"
		}, "cannot read the edits of the job", false},
		"a file that is now a link": {func(w *watched) {
			w.fail["ReadFile"] = []error{job.ErrInvalid}
		}, "cannot read the files at the commit", true},
		"a file that is too large": {func(w *watched) {
			w.fail["ReadFile"] = []error{forge.ErrTooLarge}
		}, "cannot read the files at the commit", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newClosed(t)
			tt.change(w)

			if err := w.verify(verifyKey, 0); err != nil || w.opened != tt.opens {
				t.Fatalf("verify = %v, opened %t; want a result, opened %t", err, w.opened, tt.opens)
			}

			w.wantVerdict(job.VerificationUnknown, "", tt.reason)
		})
	}
}

// TestVerifyKeepsTheErrorOfTheStore tries again when the store does not take the result.
func TestVerifyKeepsTheErrorOfTheStore(t *testing.T) {
	t.Parallel()

	w := newClosed(t)
	w.fail["SetVerification"] = []error{errStore}

	if err := w.verify(verifyKey, 0); !errors.Is(err, errStore) {
		t.Errorf("verify = %v, want the error of the store", err)
	}
}
