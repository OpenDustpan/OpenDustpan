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
const profileUsersPage = 10

// maxProfileUserRows is the number of job rows that ProfileUsers decodes. The
// read runs in the transaction of a delete, which stops each other write.
const maxProfileUserRows = 100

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
// id, and their number. It stops after one job more than it names, so a number
// above profile.MaxNamedJobs means that there can be more. page returns at most
// limit rows after the sequence number after, oldest first: the jobs that are not
// terminal and whose body holds the text of the ID or can hold it as an escape.
//
// A row that does not decode counts as a job that reads the profile, with no
// unit: another version of the server may read it. A cancel of the damaged job
// makes the row terminal, and then it counts no more. After maxProfileUserRows
// rows, the rows that are left count as one such job.
func ProfileUsers(
	id profile.ID, page func(after int64, limit int32) ([]Row, error),
) (map[job.ID]identity.Object, int, error) {
	var (
		out   = map[job.ID]identity.Object{}
		count int
		after int64
	)

	for range maxProfileUserRows / profileUsersPage {
		rows, err := page(after, profileUsersPage)
		if err != nil {
			return nil, 0, err
		}

		for i := range rows {
			after = rows[i].Seq

			unit, ok := profileUse(&rows[i], id)
			if !ok {
				continue
			}

			count++

			if count > profile.MaxNamedJobs {
				return out, count, nil
			}

			out[rows[i].ID] = unit
		}

		if len(rows) < profileUsersPage {
			return out, count, nil
		}
	}

	return out, count + 1, nil
}

// profileUse returns the unit of the job of the row r, and false when it does not read the
// profile id.
func profileUse(r *Row, id profile.ID) (identity.Object, bool) {
	j, err := jobOf(r)
	if err != nil {
		return identity.Object{}, true
	}

	for i := range j.Spec.Profiles {
		for _, rev := range j.Spec.Profiles[i].Revisions() {
			if rev.ID == string(id) {
				return j.Spec.Unit, true
			}
		}
	}

	return j.Spec.Unit, false
}
