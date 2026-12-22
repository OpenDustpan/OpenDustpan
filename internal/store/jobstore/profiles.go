package jobstore

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// maxProfileUserBytes is the size of the job bodies that ProfileUsers decodes. The
// read runs in the transaction of a delete, which stops each other write.
const maxProfileUserBytes = 64 << 20

// OpenJob is a job that is not terminal and that can read a profile, with the size
// of its body.
type OpenJob struct {
	ID    job.ID
	Bytes int64
}

// ProfileReaders are the jobs that read a profile.
type ProfileReaders struct {
	// Jobs holds at most profile.MaxNamedJobs jobs with their units.
	Jobs map[job.ID]identity.Object
	// Count is their number. A number above profile.MaxNamedJobs means that there
	// can be more.
	Count int
	// Unchecked reports that some jobs are too large to check.
	Unchecked bool
}

// Any reports whether a job reads the profile or can read it.
func (r ProfileReaders) Any() bool { return r.Count > 0 || r.Unchecked }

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

// ProfileUsers returns the jobs of found that read the profile id. found holds
// the jobs that are not terminal and whose body holds the text of the ID or can
// hold it as an escape, oldest first. read returns the row of one of them. It
// stops after one job more than it names, and before the bodies are larger than
// maxProfileUserBytes.
//
// A job that names the ID in another field is not a reader. A row that does not
// decode counts as a job that reads the profile, with no unit: another version of
// the server may read it. A cancel of the damaged job makes the row terminal, and
// then it counts no more.
func ProfileUsers(id profile.ID, found []OpenJob, read func(job.ID) (Row, error)) (ProfileReaders, error) {
	out := ProfileReaders{Jobs: map[job.ID]identity.Object{}, Count: 0, Unchecked: false}
	left := int64(maxProfileUserBytes)

	for _, f := range found {
		left -= f.Bytes
		if left < 0 {
			out.Unchecked = true

			return out, nil
		}

		row, err := read(f.ID)
		if err != nil {
			return ProfileReaders{}, err
		}

		unit, ok := profileUse(&row, id)
		if !ok {
			continue
		}

		out.Count++

		if out.Count > profile.MaxNamedJobs {
			return out, nil
		}

		out.Jobs[f.ID] = unit
	}

	return out, nil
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
