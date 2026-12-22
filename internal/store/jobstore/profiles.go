package jobstore

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// profileUsersPage is the number of job rows that ProfileUsers holds in memory.
const profileUsersPage = 50

// checkProfilesLive refuses a job with a profile that is not live in the
// namespace of the fence. The pins are older than this transaction, so a delete
// of the profile can be between the two. The delete reads the job rows in its own transaction, so
// no order of the two writes leaves an open job with a deleted profile.
func checkProfilesLive(ctx context.Context, tx Tx, j *job.Job, ns namespace.Name) error {
	// The check of the pins comes first: a pin with no content names no profile,
	// and it is an invalid job and not a deleted profile.
	if err := job.CheckProfilePins(j.Spec.Unit, j.Spec.Profiles); err != nil {
		return fmt.Errorf("create job %s: %w", j.ID, err)
	}

	seen := map[string]bool{}

	for i := range j.Spec.Profiles {
		for _, r := range j.Spec.Profiles[i].Revisions() {
			if seen[r.ID] {
				continue
			}

			seen[r.ID] = true

			live, err := tx.ProfileLive(ctx, ns, profile.ID(r.ID))
			if err != nil {
				return fmt.Errorf("read a profile of the job: %w", err)
			}

			if !live {
				return fmt.Errorf("%w: the profile %s was deleted", profile.ErrNotFound, r.Name)
			}
		}
	}

	return nil
}

// ProfileUsers returns the first profile.MaxNamedJobs jobs that read the profile
// id, and the number of all such jobs. page returns at most limit rows after the
// sequence number after, oldest first: the jobs that are not terminal and whose
// body holds the text of the ID.
//
// A row that does not decode counts as a job that reads the profile, with no
// unit: another version of the server may read it. A cancel of the damaged job
// makes the row terminal, and then it counts no more.
func ProfileUsers(
	id profile.ID, page func(after int64, limit int32) ([]Row, error),
) ([]profile.JobUse, int, error) {
	var (
		out   []profile.JobUse
		count int
		after int64
	)

	for {
		rows, err := page(after, profileUsersPage)
		if err != nil {
			return nil, 0, err
		}

		for i := range rows {
			after = rows[i].Seq

			use, ok := profileUse(&rows[i], id)
			if !ok {
				continue
			}

			count++

			if len(out) < profile.MaxNamedJobs {
				out = append(out, use)
			}
		}

		if len(rows) < profileUsersPage {
			return out, count, nil
		}
	}
}

// profileUse returns the job of the row r, and false when it does not read the
// profile id.
func profileUse(r *Row, id profile.ID) (profile.JobUse, bool) {
	use := profile.JobUse{ID: string(r.ID), Unit: identity.Object{}}

	j, err := jobOf(r)
	if err != nil {
		return use, true
	}

	use.Unit = j.Spec.Unit

	for i := range j.Spec.Profiles {
		for _, rev := range j.Spec.Profiles[i].Revisions() {
			if rev.ID == string(id) {
				return use, true
			}
		}
	}

	return use, false
}
