package profile

import (
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// DeletedRetention is the default recovery window of a deleted profile: the
// time from the delete to the purge. In this window a restore brings the
// profile back with its ID, its revisions and its data key. The server uses
// the soft-delete retention of the units, which has this default.
const DeletedRetention = 30 * 24 * time.Hour

// MaxPurgePage is the largest number of profiles that one call of
// Store.Expired answers.
const MaxPurgePage = 100

// MaxNamedJobs is the largest number of jobs in InUseError.Jobs.
const MaxNamedJobs = 10

// MaxNamedAttached is the largest number of objects in InUseError.Attached.
const MaxNamedAttached = 10

// InUseError reports a delete of a profile that live profiles import or read
// with profiles[...], or that has an attachment. Referrers names each profile,
// with the revision that holds the read. Attached holds the objects of the first
// attachments, at most MaxNamedAttached, and AttachedCount is the number of the
// attachments. The service leaves out each object that the caller may not read.
// The number still counts it. It wraps ErrInUse.
type InUseError struct {
	Profile   Name
	Referrers []Referrer
	Attached  []identity.Object
	// AttachedCount is the number of attachments of the profile.
	AttachedCount int
	// Jobs holds the unit of jobs that are not terminal and that read the
	// profile, at most MaxNamedJobs. The unit is empty when the server cannot
	// read the job. The service leaves out each job that the caller may not
	// read. JobsCount is their number. A
	// number above MaxNamedJobs means that there can be more.
	Jobs      map[job.ID]identity.Object
	JobsCount int
	// JobsUnchecked reports that the server did not check all jobs that did not
	// end, because they are too large together.
	JobsUnchecked bool
}

// Error implements error.
func (e *InUseError) Error() string {
	var reasons []string

	if len(e.Referrers) > 0 {
		names := make([]string, 0, len(e.Referrers))
		for _, r := range e.Referrers {
			names = append(names, string(r.Name)+" (revision "+itoa(r.Revision)+")")
		}

		reasons = append(reasons, strings.Join(names, ", ")+
			" import or read it: remove each read, then delete the profile")
	}

	if e.AttachedCount > 0 {
		reasons = append(reasons, "it has "+itoa(e.AttachedCount)+" attachments"+e.attachedNames()+
			": detach each one, then delete the profile")
	}

	if e.JobsCount > 0 {
		reasons = append(reasons, "jobs that did not end read it: "+e.jobNumber()+e.jobNames()+
			": wait for each one or cancel it, then delete the profile")
	}

	if e.JobsUnchecked {
		reasons = append(reasons, "the server cannot check all jobs that did not end, because they are too large: "+
			"wait until some of them end or cancel them, then delete the profile")
	}

	return "profile " + string(e.Profile) + " is in use: " + strings.Join(reasons, "; ")
}

// Unwrap returns ErrInUse.
func (e *InUseError) Unwrap() error { return ErrInUse }

// jobNumber returns the number of jobs as text.
func (e *InUseError) jobNumber() string {
	if e.JobsCount > MaxNamedJobs {
		return "more than " + itoa(MaxNamedJobs)
	}

	return itoa(e.JobsCount)
}

// jobNames returns the IDs of the jobs in Jobs. It says why the text does not
// name a job.
func (e *InUseError) jobNames() string {
	const hidden = " (you cannot read a job that is not named here, or the job is damaged)"

	if len(e.Jobs) == 0 {
		return hidden
	}

	names := make([]string, 0, len(e.Jobs))
	for id := range e.Jobs {
		names = append(names, string(id))
	}

	slices.Sort(names)

	text := ", for example " + strings.Join(names, ", ")
	if len(names) < min(e.JobsCount, MaxNamedJobs) {
		text += hidden
	}

	return text
}

// attachedNames returns the names of the objects in Attached.
func (e *InUseError) attachedNames() string {
	if len(e.Attached) == 0 {
		return ""
	}

	names := make([]string, 0, len(e.Attached))
	for i := range e.Attached {
		names = append(names, e.Attached[i].String())
	}

	return ", for example on " + strings.Join(names, ", ")
}

// Deletion is a soft delete of a live profile: the profile and the newest
// revision that the caller read, and the end of the recovery window.
type Deletion struct {
	Anchor

	// PurgeAfter is the end of the recovery window. A purge before it
	// changes nothing.
	PurgeAfter time.Time
}

// Deleted is a deleted profile in its recovery window. Profile holds its name
// before the delete. A live profile can hold the same name.
type Deleted struct {
	Profile

	DeletedAt  time.Time
	PurgeAfter time.Time
}

// DeletedFilter selects one page of the deleted profiles of a namespace,
// ordered by name, then by ID.
type DeletedFilter struct {
	Namespace namespace.Name
	// After is the last profile of the previous page. A zero value starts
	// at the top.
	After DeletedCursor
	// Limit is the page size, 1 or more.
	Limit int
}

// DeletedCursor is the position after one deleted profile in the order of
// DeletedFilter.
type DeletedCursor struct {
	Name Name
	ID   ID
}

// ExpiredCursor is the position after the last deleted profile of a page of
// Expired: the end of its recovery window, its namespace and its ID.
type ExpiredCursor struct {
	PurgeAfter time.Time
	Namespace  namespace.Name
	ID         ID
}

// ExpiredCursorOf returns the cursor after d.
func ExpiredCursorOf(d *Deleted) *ExpiredCursor {
	return &ExpiredCursor{PurgeAfter: d.PurgeAfter, Namespace: d.Namespace, ID: d.ID}
}

// DeletedPage is one page of deleted profiles. Next is nil on the last page.
type DeletedPage struct {
	Next     *DeletedCursor
	Profiles []Deleted
}

// Settings are the settings of a profile that a change of the settings sets.
type Settings struct {
	DeletionProtection bool
}
