// Package profile models profiles: named sets of config, secrets and
// credentials in one namespace. A save makes a numbered revision that never
// changes. Each secret of a document is sealed with the data key of the
// profile before it reaches the store.
//
// The package is tool-neutral. It imports no tool package, no transport and
// no store adapter. This version holds the create, read, list, save and
// delete of profiles, the document rules for entries, the sealing of secrets,
// the rule for a routing change, the open of a profile and its sessions. The
// provider blocks, the drafts and the rotation are not in it: an open refuses
// a profile that holds a provider block.
package profile

import (
	"errors"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Sentinel errors returned by this package and by Store implementations.
// A port wraps them with fmt.Errorf("...: %w", err), and an adapter turns
// each driver error into one of them.
var (
	// ErrInvalid reports a bad name, ID, field or document.
	ErrInvalid = errors.New("invalid profile")
	// ErrNotFound reports an unknown profile or revision.
	ErrNotFound = errors.New("profile not found")
	// ErrConflict reports a name in use, or a write on a stale read.
	ErrConflict = errors.New("profile conflict")
	// ErrSchemaVersion reports a document with a higher schemaVersion than
	// the server reads.
	ErrSchemaVersion = errors.New("profile document schema version is too high")
	// ErrLimit reports a write above a limit. The message names the limit.
	ErrLimit = errors.New("profile limit reached")
	// ErrUnknownObject reports a stack, a workspace or a collection that does
	// not exist, or that the caller cannot see. An attachment gets it for an
	// object that is not live in the namespace under the stable ID of the call.
	ErrUnknownObject = errors.New("the stack, the workspace or the collection does not exist, or you cannot see it")
	// ErrProvider reports a profile that holds a provider block: the open
	// cannot run it yet. The message names the block.
	ErrProvider = errors.New("profile needs a provider")
	// ErrNeverStore reports an open that asks a value marked never store.
	// The message names the path.
	ErrNeverStore = errors.New("profile value is never stored")
	// ErrFinal reports an open that replaces or removes a value that an
	// earlier profile marked final. The message names the path and both
	// profiles.
	ErrFinal = errors.New("profile value is final")
	// ErrReference reports an expression that reads a name other than
	// values. The message names the profile and the path.
	ErrReference = errors.New("profile expression reads an unknown name")
	// ErrUnfinished reports an expression that did not finish: it reached the
	// time limit, or the server had no free run. The expression can be correct,
	// so a second open can succeed. The message names the profile and the path.
	ErrUnfinished = errors.New("profile expression did not finish")
	// ErrImportCycle reports imports that make a cycle. The message names
	// the cycle.
	ErrImportCycle = errors.New("profile imports make a cycle")
	// ErrFreshRequired reports a reveal with no check of a fresh
	// authentication. The read fails closed: no value leaves.
	ErrFreshRequired = errors.New("a reveal needs a fresh authentication")
	// ErrInUse reports a delete of a profile that a live profile imports or
	// reads. An *InUseError names each one.
	ErrInUse = errors.New("profile is in use")
	// ErrDeletionProtected reports a delete of a profile whose deletion
	// protection is on.
	ErrDeletionProtected = errors.New("profile has deletion protection")
)

// RoutingError reports a change that moves where secrets go and that the
// caller may not make, because the caller lacks profile:open. Changes names
// each block, import or path that the change touches. It is empty for a caller with
// no profile:read, who does not get the names. It wraps identity.ErrDenied.
type RoutingError struct {
	Changes []string
	// MissingIDs names the stored secrets of Changes that arrived with no $id.
	MissingIDs []string
}

// Error implements error.
func (e *RoutingError) Error() string {
	if len(e.Changes) == 0 {
		return "this change moves where secrets go and needs profile:open: " + namesLeftOut
	}

	text := "this change moves where secrets go (" + strings.Join(e.Changes, ", ") + ") and needs profile:open"

	if slices.Contains(e.Changes, topExecution) {
		text += ": a command of the execution block can send the secrets of its job to another place"
	}

	if len(e.MissingIDs) == 0 {
		return text
	}

	return text + ". These $sealed values have no $id: " + strings.Join(e.MissingIDs, ", ") +
		". Read the profile again and keep the $id line of each entry"
}

// Unwrap returns identity.ErrDenied.
func (e *RoutingError) Unwrap() error { return identity.ErrDenied }

// Limits of this version.
const (
	// MaxProfiles is the largest number of live profiles in a namespace.
	MaxProfiles      = 1000 // MaxDocumentBytes is the largest document text.
	MaxDocumentBytes = 256 << 10
	// MaxLeaves is the largest number of leaves in values.
	MaxLeaves = 4096
	// MaxDepth is the deepest nesting of values.
	MaxDepth = 32
	// MaxPathBytes is the longest path of a value: its keys, joined with dots. Each
	// value under a key repeats the key in its path, so one long key makes a compare
	// of two documents slow.
	MaxPathBytes = 512
	// MaxProviderBlocks is the largest number of provider blocks.
	MaxProviderBlocks = 64
	// MaxRotatorBlocks is the largest number of rotator blocks.
	MaxRotatorBlocks = 16
	// MaxImports is the largest number of imports.
	MaxImports = 32
	// MaxDescription is the longest description, in characters.
	MaxDescription = 1000
	// SchemaVersion is the document schema version that the server reads.
	SchemaVersion = 1
)

// Limits of an open.
const (
	// MaxOpenRevisions is the largest number of profile revisions that one
	// open reads, and that a saved document names. The own one counts.
	MaxOpenRevisions = 64
	// MaxOpenPaths is the largest number of paths that the merged values of all
	// profiles of one open store. It limits the memory of an open.
	MaxOpenPaths = 500_000
	// MaxOpenPathBytes is the largest size of the paths of the own values of all
	// profiles that one open reads.
	MaxOpenPathBytes = 32 << 20
	// MaxOpenDepth is the deepest import chain that one open follows.
	MaxOpenDepth = 16
)

// Profile is the metadata of one profile. The newest revision is Latest.
type Profile struct {
	ID        ID
	Namespace namespace.Name
	Name      Name
	// Latest is the number of the newest revision.
	Latest    int
	CreatedAt time.Time
	CreatedBy string
	UpdatedAt time.Time
	// DeletionProtection makes each delete fail with ErrDeletionProtected
	// until a change of the settings turns it off.
	DeletionProtection bool
}

// ETag returns the entity tag of the profile. It names the newest revision.
func (p Profile) ETag() string {
	return `"` + string(p.ID) + "." + itoa(p.Latest) + `"`
}

// Revision is one saved document. It never changes. Document is the stored
// text: each secret in it is a sealed value.
type Revision struct {
	Profile  ID
	Number   int
	Document []byte
	// SHA256 is the hex SHA-256 of Document.
	SHA256    string
	Author    string
	CreatedAt time.Time
	// Reason is an optional note of at most 500 characters.
	Reason string
	// Reads holds the ID of each profile that Document imports or reads
	// with profiles[...], each once, in ID order. The service resolves the
	// names of the document at the save. The store keeps them as the
	// referrer index (Store.Referrers).
	Reads []ID
	// Units holds the source of each key of each block that reads the outputs
	// of units, in the order of the block and the key. A save resolves it from
	// the text, and a rollback copies it: the text of a source never decides
	// what an open reads. A purge of a source does not change it.
	Units []UnitRead
	// Retracted is set when a person retracted the revision: nobody opens
	// it, imports it, rolls back to it or tags it. It is nil for a revision
	// that is not retracted. A retraction never changes the document.
	Retracted *Retraction
}

// UnitRead is one source of a block that reads the outputs of units.
type UnitRead struct {
	// Block is the name of the block, and Key is its key under with.units.
	Block string
	Key   string
	// Unit carries the stable ID of the source. Its name is the name at the
	// save. It is for people only, for example when the source is gone.
	Unit identity.Object
}

// Referrer is a live profile whose newest revision imports a profile or
// reads it with profiles[...].
type Referrer struct {
	ID   ID
	Name Name
	// Revision is the newest revision of the referrer, which holds the
	// read.
	Revision int
}

// Filter selects one page of profiles of a namespace, ordered by name.
type Filter struct {
	Namespace namespace.Name
	// Folder limits the list to the profiles of one folder. Empty means all.
	Folder string
	// After is the last name of the previous page. Empty starts at the top.
	After Name
	// Limit is the page size, 1 or more.
	Limit int
}

// Page is one page of profiles. Next is the value of After for the next
// page, and empty on the last page.
type Page struct {
	Profiles []Profile
	Next     Name
}
