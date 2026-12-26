package job_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// hostileOtherJob stores the job id with one step, whose log version is the
// version of ref. Its unit is in the namespace of unit. It copies the phases of
// the job approveID, so the copy does not share a step with it.
func hostileOtherJob(r *rig, id job.ID, unit identity.Object, ref job.LogRef) {
	base := r.store.jobs[approveID]

	other := base
	other.ID = id
	other.Spec.Unit = unit
	other.Phases = slices.Clone(base.Phases)
	other.Phases[0].Steps = []job.StepRecord{{
		Name: "plan", Token: 1, ExitCode: 0, StartedAt: ref.CreatedAt, FinishedAt: ref.ClosedAt, Log: &ref,
		Earlier:     nil,
		CleanupMode: "",
		RunAs:       nil,
	}}

	r.store.jobs[id] = other
}

// TestRedactHostileServiceRefusesBeforeAnyBlobRead sends each hostile version
// to the service alone, with the boundary and the store not in the path. The
// service must refuse it before it opens a blob, writes a version, or redacts.
func TestRedactHostileServiceRefusesBeforeAnyBlobRead(t *testing.T) {
	t.Parallel()

	foreign, err := identity.UnitObject("opentofu", "other-ns", "unt-foreign")
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	closed := time.Date(2026, time.October, 1, 9, 0, 0, 0, time.UTC)
	versionOf := func(id string) job.LogRef {
		return job.LogRef{
			ID: id, ItemKey: "itk-x", Version: 1, Chunks: 1, SHA256: "", Size: 20, CreatedAt: closed,
			ClosedAt: closed, ExpiresAt: time.Time{}, RedactedAt: time.Time{}, ReplacedBy: "", Matches: 0,
			Replaces: "",
		}
	}

	tests := []struct {
		seed    func(r *rig)
		mod     func(*job.LogRef)
		name    string
		id      job.ID
		version string
		want    error
		// wantAsked, when it is not nil, is what the authorizer must have been
		// asked, in order.
		wantAsked func(r *rig) []string
	}{
		{
			name:    "a version of another job of the namespace",
			id:      approveID,
			version: "jlv-9",
			seed: func(r *rig) {
				hostileOtherJob(r, "job-other", r.unit, versionOf("jlv-9"))
			},
			mod:       nil,
			want:      job.ErrNotFound,
			wantAsked: nil,
		},
		{
			// The request names the foreign job itself, and the foreign job holds the
			// version. The caller holds rights on the unit of the request only, so the
			// check of job:read on the unit of the foreign job is what refuses: the
			// service asks it, and it never asks for unit:redact there.
			name:    "a version of a job in another namespace",
			id:      "job-foreign",
			version: "jlv-8",
			seed: func(r *rig) {
				hostileOtherJob(r, "job-foreign", foreign, versionOf("jlv-8"))
			},
			mod:  nil,
			want: job.ErrNotFound,
			wantAsked: func(*rig) []string {
				return []string{string(job.ActionJobRead) + " " + foreign.String()}
			},
		},
		{
			name:      "a version of a step that still runs",
			id:        approveID,
			version:   redactLogID,
			seed:      nil,
			mod:       func(l *job.LogRef) { l.ClosedAt = time.Time{} },
			want:      history.ErrInProgress,
			wantAsked: nil,
		},
		{
			name:      "a version that is redacted already",
			id:        approveID,
			version:   redactLogID,
			seed:      nil,
			mod:       func(l *job.LogRef) { l.RedactedAt = closed },
			want:      history.ErrRedacted,
			wantAsked: nil,
		},
		{
			// A version that a newer version replaced and that is not redacted yet is
			// the retry of a redaction: the service redacts it. A replaced version
			// that is redacted already is refused.
			name:    "a replaced version that is redacted already",
			id:      approveID,
			version: redactLogID,
			seed: func(r *rig) {
				older := versionOf(redactLogID)
				older.RedactedAt = closed

				current := versionOf("jlv-2")
				current.Replaces = redactLogID

				r.seed(func(j *job.Job) {
					j.Phases[0].Steps = []job.StepRecord{{
						Name: "plan", Token: 1, ExitCode: 0, StartedAt: closed, FinishedAt: closed, Log: &current,
						Earlier:     []job.LogRef{older},
						CleanupMode: "",
						RunAs:       nil,
					}}
				})
			},
			mod:       nil,
			want:      history.ErrRedacted,
			wantAsked: nil,
		},
		{
			// The text matches, so only the refusal before the read hides that.
			name:    "a proxy log",
			id:      approveID,
			version: "jlv-7",
			seed: func(r *rig) {
				var l job.ProxyLog

				text := versionOf("jlv-7")
				l.Session, l.Log = "rps-1", &text

				r.seed(func(j *job.Job) { j.Phases[0].ProxyLogs = []job.ProxyLog{l} })
			},
			mod:       nil,
			want:      job.ErrInvalid,
			wantAsked: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			arts := newSvcArtifacts("token=hunter2")
			r := redactRig(t, arts)
			r.seedLog(tc.mod)

			if tc.seed != nil {
				tc.seed(r)
			}

			_, err := r.svc.RedactLog(t.Context(), actorOf("carol"), tc.id, job.RedactRequest{
				Version: tc.version, Substitutions: subsOf("hunter2"), Reason: "a token in the log",
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("RedactLog = %v, want %v", err, tc.want)
			}

			if tc.wantAsked != nil && !slices.Equal(r.authz.asked, tc.wantAsked(r)) {
				t.Errorf("the authorizer was asked %v, want %v", r.authz.asked, tc.wantAsked(r))
			}

			// A refused redaction opens no blob, writes no version and redacts nothing.
			if len(arts.calls) != 0 {
				t.Errorf("a refused redaction made the calls %v, want none", arts.calls)
			}
		})
	}
}
