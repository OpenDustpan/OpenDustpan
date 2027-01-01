package profilecarry_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/profilecarry"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/profile"
)

const (
	nsID = "ns-a"
	prf  = "prf-a1"
)

// candidate is a retraction of revision number before the swap, of a profile
// whose newest revision in the backup is latest.
func candidate(number, latest, replacement int64) profilecarry.Candidate {
	return profilecarry.Candidate{
		NamespaceID: nsID, ProfileID: prf, Number: number, Before: number, Namespace: "acme", Profile: "team/app",
		Latest:      latest,
		Replacement: replacement, SameDocument: true,
	}
}

// revisions returns the revisions 1 to latest of the backup. It holds a
// retraction of each of retracted.
func revisions(latest int64, retracted ...int64) []profilecarry.Revision {
	var out []profilecarry.Revision

	for n := int64(1); n <= latest; n++ {
		out = append(out, profilecarry.Revision{
			NamespaceID: nsID, ProfileID: prf, Number: n, Retracted: slices.Contains(retracted, n),
		})
	}

	return out
}

// TestDecideReplacement proves which replacement a retraction gets: the one
// before the swap, else the newest earlier revision, else the newest one, and
// none only when no revision is left.
func TestDecideReplacement(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		candidates []profilecarry.Candidate
		revisions  []profilecarry.Revision
		want       []int64
	}{
		{name: "the same", candidates: []profilecarry.Candidate{candidate(2, 4, 4)}, revisions: revisions(4), want: []int64{4}},
		{
			name: "not in the backup, newest earlier", candidates: []profilecarry.Candidate{candidate(3, 4, 5)},
			revisions: revisions(4), want: []int64{2},
		},
		{
			name: "retracted in the backup", candidates: []profilecarry.Candidate{candidate(3, 4, 2)},
			revisions: revisions(4, 2), want: []int64{1},
		},
		{
			name: "no earlier revision, newest one", candidates: []profilecarry.Candidate{candidate(1, 3, 9)},
			revisions: revisions(3), want: []int64{3},
		},
		{
			name: "each retraction closes the other", revisions: revisions(3),
			candidates: []profilecarry.Candidate{candidate(1, 3, 2), candidate(2, 3, 9), candidate(3, 3, 9)},
			want:       []int64{0, 0, 0},
		},
		{
			name: "no replacement before the swap", candidates: []profilecarry.Candidate{candidate(2, 2, 0)},
			revisions: revisions(2), want: []int64{1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			plan := profilecarry.Decide(
				profilecarry.Input{Candidates: tc.candidates, Revisions: tc.revisions, Tags: nil},
			)

			got := make([]int64, 0, len(plan.Copies))
			for _, c := range plan.Copies {
				got = append(got, c.Replacement)
			}

			if !slices.Equal(got, tc.want) {
				t.Errorf("replacements = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestDecideRenumbersARevision proves that a document with another number in the
// backup is retracted under that number, and that the old replacement, whose
// number can name another document, does not count.
func TestDecideRenumbersARevision(t *testing.T) {
	t.Parallel()

	c := candidate(2, 3, 3)
	c.Before = 5

	plan := profilecarry.Decide(profilecarry.Input{
		Candidates: []profilecarry.Candidate{c}, Revisions: revisions(3), Tags: nil,
	})

	want := profilecarry.Copy{NamespaceID: nsID, ProfileID: prf, Number: 2, Before: 5, Replacement: 1}
	if len(plan.Copies) != 1 || plan.Copies[0] != want {
		t.Fatalf("copies = %+v, want %+v", plan.Copies, want)
	}

	got := plan.Counts.Revisions[0]
	if got.Revision != 2 || got.RevisionBefore != 5 || !got.ReplacementChanged {
		t.Errorf("the result holds %+v, want revision 2, which was 5, with another replacement", got)
	}

	const text = "retracted, which had the number 5, replacement 1 in place of 3"
	if object := plan.Changes[0].Entry("", time.Unix(0, 0)).Object; !strings.HasSuffix(object, text) {
		t.Errorf("the entry says %q, want the end %q", object, text)
	}
}

// TestDecideBoundsTheTags proves that a record names profile.MaxTags tags at
// most, and that the count covers all of them. A stored record with more tags
// does not decode.
func TestDecideBoundsTheTags(t *testing.T) {
	t.Parallel()

	in := profilecarry.Input{
		Candidates: []profilecarry.Candidate{candidate(1, 2, 2)},
		Revisions:  revisions(2),
		Tags:       nil,
	}
	for i := range profile.MaxTags + 1 {
		in.Tags = append(in.Tags, profilecarry.Tag{
			NamespaceID: nsID, ProfileID: prf, Name: "t" + strconv.Itoa(i), Number: 1,
		})
	}

	got := profilecarry.Decide(in).Counts
	if got.RefusedTags != profile.MaxTags+1 || len(got.Revisions[0].Tags) != profile.MaxTags {
		t.Errorf("%d tags counted and %d named, want %d and %d",
			got.RefusedTags, len(got.Revisions[0].Tags), profile.MaxTags+1, profile.MaxTags)
	}
}

// TestDecideBoundsTheResult proves that the result names the first records
// only, with the open revisions first, and that each record has its change.
func TestDecideBoundsTheResult(t *testing.T) {
	t.Parallel()

	const all = backup.MaxReportedRetractions + 5

	in := profilecarry.Input{Candidates: nil, Revisions: revisions(all + 1), Tags: nil}
	for n := int64(1); n <= all; n++ {
		in.Candidates = append(in.Candidates, candidate(n, all+1, all+1))
	}

	in.Candidates[all-1].SameDocument = false

	plan := profilecarry.Decide(in)
	got := plan.Counts

	if got.Kept != all-1 || got.OtherDocuments != 1 || len(plan.Changes) != all || len(plan.Copies) != all-1 {
		t.Errorf("kept %d, other %d, %d changes, %d copies; want %d, 1, %d, %d",
			got.Kept, got.OtherDocuments, len(plan.Changes), len(plan.Copies), all-1, all, all-1)
	}

	if len(got.Revisions) != backup.MaxReportedRetractions || got.Revisions[0].Retracted ||
		got.Revisions[0].Revision != all {
		t.Errorf("the result names %d revisions and starts with %+v, want %d with the open one first",
			len(got.Revisions), got.Revisions[0], backup.MaxReportedRetractions)
	}
}

// TestDecideRefusesHostileNames proves that a name of a backup that no server
// makes reaches no result and no audit entry, and that the revision stays
// retracted.
func TestDecideRefusesHostileNames(t *testing.T) {
	t.Parallel()

	for _, hostile := range []string{"", "a\nb", "a\x1b[2J", "a\u202eb", "$(id)", strings.Repeat("a", 5000)} {
		c := candidate(1, 2, 2)
		c.Namespace, c.Profile = hostile, hostile

		plan := profilecarry.Decide(profilecarry.Input{
			Candidates: []profilecarry.Candidate{c}, Revisions: revisions(2),
			Tags: []profilecarry.Tag{{NamespaceID: nsID, ProfileID: prf, Name: hostile, Number: 1}},
		})

		if len(plan.Copies) != 1 || plan.Counts.RefusedTags != 1 {
			t.Fatalf("name %.20q: plan = %+v, want one retraction and one tag", hostile, plan)
		}

		const unknown = "(name not valid)"

		got := plan.Counts.Revisions[0]
		if got.Namespace != unknown || got.Profile != unknown || !slices.Equal(got.Tags, []string{unknown}) {
			t.Errorf("name %.20q: the result holds %+v, want %q", hostile, got, unknown)
		}

		want := "restore kept revision 1 of profile " + unknown + " (" + prf + ") of namespace " + unknown +
			" retracted, replacement 2, refused tags " + unknown
		if object := plan.Changes[0].Entry("", time.Unix(0, 0)).Object; object != want {
			t.Errorf("name %.20q: the entry says %.300q, want %q", hostile, object, want)
		}
	}
}

func TestRenumberingAloneDoesNotChangeTheReplacementNumber(t *testing.T) {
	t.Parallel()

	for _, n := range []int64{0, 1} {
		c := candidate(n+1, n+1, n)
		c.Before = 5
		plan := profilecarry.Decide(profilecarry.Input{
			Candidates: []profilecarry.Candidate{c}, Revisions: revisions(n + 1), Tags: nil,
		})
		got := plan.Counts.Revisions[0]
		if got.ReplacementChanged || got.Replacement != n || plan.Counts.ChangedReplacements != 0 {
			t.Errorf("expected replacement %d to stay unchanged, got %+v", n, plan.Counts)
		}

		if object := plan.Changes[0].Entry("", time.Unix(0, 0)).Object; strings.Contains(object, "in place of") {
			t.Errorf("unchanged replacement in audit entry: %q", object)
		}
	}
}
