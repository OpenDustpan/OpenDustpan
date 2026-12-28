package profile

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// Store persists profiles and their revisions.
//
// Each method that writes takes the fence of the namespace and the audit
// entries of the write. The store checks the fence and appends each entry, in
// order, in the transaction of the write: all commit, or none. A write
// returns namespace.ErrFenced for a stale fence, namespace.ErrNotFound for an
// unknown namespace, audit.ErrInvalidEntry for an entry that fails validation
// or names another namespace, ErrInvalid for an empty slice of entries, and
// changes nothing on an error.
//
// When the context of a write carries an idempotency.Completion, the store
// stores the answer of the request in the transaction of the write. It then
// returns idempotency.ErrLost, and changes nothing, when the pending record
// of the request is not in place.
//
// A profile is in one namespace. A name is unique among the live profiles of
// a namespace. A deleted profile keeps its ID, its revisions and its data key
// until a purge, and frees its name.
//
// The rules of a write above hold for each write of RevisionStore, TagStore
// and LabelStore too.
type Store interface {
	// Create stores p with revision r, which has number 1, and returns the
	// stored profile. ErrConflict for a name in use, ErrLimit above
	// MaxProfiles, ErrInvalid for a profile or revision that fails the
	// rules of this package. The read and each write of a revision keep
	// Revision.Reads: ErrInvalid for an ID that is not valid, that is twice
	// in the list, or that is the ID of the profile itself.
	Create(ctx context.Context, p Profile, r Revision, fence namespace.Fence, e []audit.Entry) (Profile, error)
	// Get reads one live profile by ID or by name. ErrNotFound.
	Get(ctx context.Context, ns namespace.Name, ref Ref) (Profile, error)
	// List reads one page of live profiles ordered by name. ErrInvalid for
	// a Limit below 1. An unknown namespace reads as an empty page.
	List(ctx context.Context, q Filter) (Page, error)

	RevisionStore
	TagStore
	LabelStore
	Lifecycle
}

// Lifecycle is the part of Store that deletes, restores, purges and sets the
// settings of a profile. Each write follows the rules of the writes of Store.
type Lifecycle interface {
	// DeletedNewest reads the deleted profile id of ns and its newest
	// revision. ErrNotFound for a profile that is live, unknown or purged.
	// It also returns ErrNotFound if the recovery window ended at or before at.
	// Restore checks the window again in its write transaction.
	DeletedNewest(ctx context.Context, ns namespace.Name, id ID, at time.Time) (Profile, Revision, error)
	// Delete is the soft delete of a live profile: its name is free at once,
	// and its revisions, its reads and its data key stay until d.PurgeAfter.
	// With d.Latest above 0 it returns ErrConflict when the newest revision
	// is another. An *InUseError (ErrInUse) when the newest revision of a
	// live profile reads it or when it has an attachment, ErrDeletionProtected when its deletion
	// protection is on, ErrInvalid for a PurgeAfter that is not after the
	// time of the first entry, ErrNotFound.
	Delete(ctx context.Context, d Deletion, fence namespace.Fence, e []audit.Entry) error
	// Restore brings back the deleted profile at.ID in its recovery window,
	// with its ID, its name, its revisions and its settings, and returns
	// it. The time of the first entry must be before the end of the
	// window. ErrNotFound for a profile that is live, unknown, purged or
	// past its window. ErrConflict when a live profile holds the name (the
	// error names that profile), or when the newest revision reads a
	// profile that is not live (the error names it). ErrLimit above
	// MaxProfiles. at.Latest names the newest revision that the caller
	// checked: ErrConflict when the newest revision is another, and
	// ErrInvalid below 1.
	Restore(ctx context.Context, at Anchor, fence namespace.Fence, e []audit.Entry) (Profile, error)
	// ListDeleted reads one page of the deleted profiles of a namespace that
	// a purge has not removed, ordered by name, then by ID. ErrInvalid for a
	// Limit below 1. An unknown namespace reads as an empty page.
	ListDeleted(ctx context.Context, q DeletedFilter) (DeletedPage, error)
	// Expired reads at most limit deleted profiles of every namespace whose
	// recovery window ended at or before now, the oldest end first, then by
	// the name of the namespace and the ID, in byte order. A non-nil after
	// reads the profiles after that position only. ErrInvalid for a limit
	// below 1 or above MaxPurgePage.
	Expired(ctx context.Context, now time.Time, after *ExpiredCursor, limit int) ([]Deleted, error)
	// Purge is the final delete of the deleted profile at.ID whose recovery
	// window ended at or before dueBy. In one transaction it deletes the
	// revisions with their sources, the retractions, the tags, the labels, every read of the profile and every read of
	// another revision that names it, its open sessions, its data key (the key of
	// the scope of the namespace and the profile ID) and the profile row.
	// The audit entries stay. ErrNotFound for a profile that is live,
	// unknown, purged or still in its window. at.Latest must be 0.
	Purge(ctx context.Context, at Anchor, dueBy time.Time, fence namespace.Fence, e []audit.Entry) error
	// SetSettings sets the settings of a live profile and returns it. With
	// at.Latest above 0 it returns ErrConflict when the newest revision is
	// another. ErrNotFound.
	SetSettings(ctx context.Context, at Anchor, s Settings, fence namespace.Fence, e []audit.Entry) (Profile, error)
}

// RevisionStore reads and writes the revisions of a live profile. Each write
// follows the rules of Store.
type RevisionStore interface {
	// Revision reads the revision that at names, of a live profile. An At
	// with Number 0 and no Tag, or with the Tag latest, reads the newest
	// revision. An At with another Tag reads the revision that the tag names.
	// ErrNotFound for an unknown profile, revision or tag, ErrInvalid for a
	// negative number, a tag name that is not valid, or an At with both a
	// Number and a Tag.
	Revision(ctx context.Context, ns namespace.Name, id ID, at At) (Revision, error)
	// Revisions reads the revisions of a live profile, newest first, with
	// a number below before (0 means from the newest), at most limit.
	// ErrNotFound for an unknown profile.
	Revisions(ctx context.Context, ns namespace.Name, id ID, before, limit int) ([]Revision, error)
	// Save adds revision r on top of the revision that at names and moves
	// the newest revision to it. r.Number must be at.Latest+1. ErrConflict
	// when at.Latest is not the newest revision, ErrNotFound, ErrInvalid. It
	// returns the updated profile.
	Save(ctx context.Context, at Anchor, r Revision, fence namespace.Fence, e []audit.Entry) (Profile, error)
	// Referrers reads the live profiles of the namespace whose newest
	// revision holds id in Revision.Reads, ordered by name. A profile is
	// never its own referrer. An unknown namespace or profile reads as an
	// empty list.
	Referrers(ctx context.Context, ns namespace.Name, id ID) ([]Referrer, error)
	// Retract marks revision r.Number as retracted with r.Record, and moves
	// each of its tags to r.Record.Replacement. ErrInvalid for a retract that
	// Retract.Check refuses, that names another namespace than the fence, or
	// whose replacement is retracted; ErrNotFound for an unknown profile,
	// revision or replacement; ErrConflict when the newest revision is not
	// r.Latest, when the revision is retracted, or when the tags of the
	// revision are not r.Tags.
	Retract(ctx context.Context, r Retract, fence namespace.Fence, e []audit.Entry) error
}

// TagStore reads and moves the revision tags of a live profile. Each write
// follows the rules of Store.
type TagStore interface {
	// Tags reads the tags of a live profile, ordered by name. The list never
	// holds latest. ErrNotFound for an unknown profile.
	Tags(ctx context.Context, ns namespace.Name, id ID) ([]Tag, error)
	// SetTag creates, moves or deletes one tag of a live profile, as m
	// says. ErrInvalid for a move that TagMove.Check refuses or to a
	// retracted revision, ErrConflict when
	// the tag does not name m.From (a From of 0: when the tag exists),
	// ErrNotFound for an unknown profile or an unknown revision m.To, ErrLimit
	// for a new tag above MaxTags.
	SetTag(ctx context.Context, m TagMove, fence namespace.Fence, e []audit.Entry) error
}

// LabelStore reads and replaces the labels of a profile. Each write follows
// the rules of Store.
type LabelStore interface {
	// Labels reads the labels of a live profile, in key order. ErrNotFound
	// for an unknown profile.
	Labels(ctx context.Context, ns namespace.Name, id ID) ([]Label, error)
	// SetLabels replaces the labels of a live profile with c.After.
	// ErrInvalid for a change that LabelChange.Check refuses or that names
	// another namespace than the fence, ErrConflict when the profile does not
	// hold c.Before, ErrNotFound for an unknown profile.
	SetLabels(ctx context.Context, c LabelChange, fence namespace.Fence, e []audit.Entry) error
	// LabelKeys reads each label key of the live profiles of ns with its
	// values, in key order and value order. An unknown namespace reads as an
	// empty list.
	LabelKeys(ctx context.Context, ns namespace.Name) ([]LabelKey, error)
}

// Written is what a write of the store passes to the idempotency.Completion
// of its context: the profile after the write and the revision that the
// write made. Retract passes the profile and the retracted revision. SetTag passes the profile and the tag after the
// move, or a nil
// Tag for a delete. SetLabels passes the profile and the labels after the
// write. Restore and SetSettings pass the profile with a nil Revision. Delete
// and Purge pass the zero value. A write that finds no Completion passes
// nothing.
type Written struct {
	Revision *Revision
	Profile  Profile
	Tag      *Tag
	Labels   []Label
}

// Anchor names a live profile and the newest revision that the caller read.
// A write on a stale anchor returns ErrConflict. A Latest of 0 names no
// revision, which only Delete accepts.
type Anchor struct {
	Namespace namespace.Name
	ID        ID
	Latest    int
}

// At names a revision of a profile by its number or by a tag. The zero value
// names the newest revision. At most one of Number and Tag is set.
type At struct {
	Number int
	Tag    TagName
}

// Check refuses an At that names a negative number, a tag name that is not
// valid, or both a number and a tag. It returns ErrInvalid.
func (a At) Check() error {
	if a.Number < 0 {
		return fmt.Errorf("%w: revision number %d", ErrInvalid, a.Number)
	}

	if a.Tag == "" {
		return nil
	}

	if a.Number != 0 {
		return fmt.Errorf("%w: name a revision by its number or by a tag, not both", ErrInvalid)
	}

	if !validTag(string(a.Tag)) {
		return fmt.Errorf("%w: tag %q is not a valid tag name", ErrInvalid, a.Tag)
	}

	return nil
}

// Newest reports whether a names the newest revision: no number and no tag,
// or the tag latest.
func (a At) Newest() bool {
	return a.Number == 0 && (a.Tag == "" || a.Tag == TagLatest)
}

// CheckReads checks the reads of a revision of the profile self, as a store
// does before it writes them: each read is a valid profile ID, the IDs are
// in strict ascending order, so no ID is twice in the list, and no read
// names self. It returns ErrInvalid. A store also checks that each read
// names a live profile of the namespace of the write.
func CheckReads(self ID, reads []ID) error {
	for i, id := range reads {
		if _, err := ParseID(string(id)); err != nil {
			return fmt.Errorf("%w: read %d: %w", ErrInvalid, i, err)
		}

		if id == self {
			return fmt.Errorf("%w: a profile cannot read itself", ErrInvalid)
		}

		if i > 0 && reads[i-1] >= id {
			return fmt.Errorf("%w: the reads must be in ascending order, each once", ErrInvalid)
		}
	}

	return nil
}

// CheckUnits checks the sources of a revision of a profile of ns, as a store
// does before it writes them: each one has a block, a valid key and a unit of
// ns with a stable ID, and the list is in strict ascending order of the block
// and the key. It returns ErrInvalid. A store also refuses the ID of a
// unit of another namespace or tool, also of a deleted one that can come back.
func CheckUnits(ns namespace.Name, units []UnitRead) error {
	for i := range units {
		u := &units[i]

		if u.Block == "" || !unitKeyRe.MatchString(u.Key) {
			return fmt.Errorf("%w: source %d has no block or no valid key", ErrInvalid, i)
		}

		if u.Unit.Namespace() != ns {
			return fmt.Errorf("%w: source %d is not in the namespace", ErrInvalid, i)
		}

		// Only a reference of a unit can have a unit ID.
		if !outputshare.ValidStableID(u.Unit.UnitID()) {
			return fmt.Errorf("%w: source %d is not a stack or a workspace with a stable ID", ErrInvalid, i)
		}

		if i > 0 && compareUnits(&units[i-1], u) >= 0 {
			return fmt.Errorf("%w: the sources must be in the order of the block and the key, each once", ErrInvalid)
		}
	}

	return nil
}

func compareUnits(a, b *UnitRead) int {
	return cmp.Or(strings.Compare(a.Block, b.Block), strings.Compare(a.Key, b.Key))
}
