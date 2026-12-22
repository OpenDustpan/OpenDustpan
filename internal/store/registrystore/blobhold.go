package registrystore

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// The purposes of a row of the table of the blob holds.
const (
	HoldPublish = "publish"
	HoldDelete  = "delete"
)

// NamedHashesQuery reads the text of each release row of one namespace that can
// name a content hash. Each adapter adds its placeholder of the namespace ID.
const NamedHashesQuery = "SELECT sums_sha256, signature_sha256, archives_json, stored_files_json " +
	"FROM registry_releases WHERE namespace_id = "

// errPartHold reports a statement that took holds on some of the hashes only.
var errPartHold = errors.New("the store took a part of the holds")

var hashRE = regexp.MustCompile(`[0-9a-f]{64}`)

// CheckHold returns registry.ErrInvalid for the zero value of a hold.
func CheckHold(hold registry.BlobHold) error {
	if hold.Holder() == "" {
		return fmt.Errorf("%w: the hold names no publish", registry.ErrInvalid)
	}

	return nil
}

// CheckDelete checks the delete d and its audit entry e before a transaction
// starts.
func CheckDelete(d registry.BlobDelete, fence namespace.Fence, e audit.Entry) error {
	if err := d.Validate(); err != nil {
		return fmt.Errorf("take a registry blob delete: %w", err)
	}

	if err := e.Validate(); err != nil {
		return fmt.Errorf("audit entry: %w", err)
	}

	if e.Namespace != fence.Namespace {
		return fmt.Errorf("%w: entry names %q, fence names %q", audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	return nil
}

// Unnamed is the set of the hashes that no row named so far.
type Unnamed struct {
	left   map[string]struct{}
	hashes []string
}

// NewUnnamed returns the set of hashes. It returns registry.ErrInvalid for a
// hash that is not a SHA-256.
func NewUnnamed(hashes []string) (*Unnamed, error) {
	u := &Unnamed{left: make(map[string]struct{}, len(hashes)), hashes: slices.Clone(hashes)}

	for _, h := range hashes {
		if len(h) != registry.SHA256Length || !hashRE.MatchString(h) {
			return nil, fmt.Errorf("%w: sha256", registry.ErrInvalid)
		}

		u.left[h] = struct{}{}
	}

	return u, nil
}

// Row removes each hash that the text of a row holds. It reads the text and not
// the document, so a row that does not decode still names its files.
func (u *Unnamed) Row(texts ...string) {
	for _, text := range texts {
		for _, h := range hashRE.FindAllString(text, -1) {
			delete(u.left, h)
		}
	}
}

// Hashes returns the hashes that are left, in the order of the call.
func (u *Unnamed) Hashes() []string {
	return slices.DeleteFunc(slices.Clone(u.hashes), func(h string) bool {
		_, ok := u.left[h]

		return !ok
	})
}

// Holds is a set of holds of one holder, for one statement of a store.
type Holds struct {
	Holder  string
	Purpose string
	// BlockedBy is the purpose of a live hold that refuses the set.
	BlockedBy string
	Hashes    []string
	TTL       time.Duration
}

// PublishHolds returns the holds of a publish. A live delete refuses them.
func PublishHolds(hold registry.BlobHold) Holds {
	return Holds{
		Holder: hold.Holder(), Purpose: HoldPublish, BlockedBy: HoldDelete, Hashes: hold.Hashes(),
		TTL: registry.PublishHoldTTL,
	}
}

// DeleteHolds returns the hold of the delete holder on one content hash. A live
// publish refuses it.
func DeleteHolds(holder, hash string) Holds {
	return Holds{
		Holder: holder, Purpose: HoldDelete, BlockedBy: HoldPublish, Hashes: []string{hash},
		TTL: registry.DeleteHoldTTL,
	}
}

// Added reports whether the statement that added n rows took the whole set. No
// row means that a live hold of the other purpose refused the set.
//
// Defense in depth: the statement adds a row for each hash or no row. This check
// stays so that a changed statement cannot take a part of a set and answer that
// the publish holds all of its files. The transaction of the caller then writes
// nothing. It does not rely on the count of the commit.
func (h Holds) Added(n int64) (bool, error) {
	switch n {
	case 0:
		return false, nil
	case int64(len(h.Hashes)):
		return true, nil
	default:
		return false, fmt.Errorf("%w: %d of %d rows", errPartHold, n, len(h.Hashes))
	}
}
