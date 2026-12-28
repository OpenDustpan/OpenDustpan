package profile

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/pkg/identity"
)

const (
	keyPreviews = "$allowUntrustedPreviews"
	keyApplies  = "$allowReviewUnitApplies"
	// blockPreviews and blockApplies are the names of the flags in a login
	// block. No block holds blockApplies.
	blockPreviews = "allowUntrustedPreviews"
	blockApplies  = "allowReviewUnitApplies"
)

// ErrFlagChange reports a change of a flag, or of what a flag allows, that the
// caller may not make because the caller lacks profile:manage. The error names each
// entry and each login block, and wraps identity.ErrDenied too.
var ErrFlagChange = errors.New("this change sets or clears a flag, or changes what a flag allows")

// FlagError refuses a change of flags for a caller with no profile:manage. It
// wraps ErrFlagChange and identity.ErrDenied. Changes names each entry and each
// login block, and never a value. It is empty for a caller with no profile:read, who
// does not get the names.
type FlagError struct {
	Changes []string
}

// Error implements error.
func (e *FlagError) Error() string {
	if len(e.Changes) == 0 {
		return ErrFlagChange.Error() + " and needs profile:manage: " + namesLeftOut
	}

	return ErrFlagChange.Error() + " (" + strings.Join(e.Changes, ", ") + ") and needs profile:manage"
}

// Unwrap returns ErrFlagChange and identity.ErrDenied.
func (e *FlagError) Unwrap() []error { return []error{ErrFlagChange, identity.ErrDenied} }

// setTrue reads a flag that is true or absent.
func setTrue(dst *bool, key string, val *yaml.Node) error {
	if err := setFlag(dst, key, val); err != nil {
		return err
	}

	if !*dst {
		return fmt.Errorf("%w: %s is true or absent: remove the key", ErrInvalid, key)
	}

	return nil
}

// checkFlags refuses a flag that does not fit the access of the entry.
func (e *Entry) checkFlags() error {
	if e.AllowUntrustedPreviews && (!e.Secret || e.Access != AccessRead) {
		return fmt.Errorf(
			"%w: %s: %s needs a secret with %s: %s",
			ErrInvalid,
			pathText(e.Path),
			keyPreviews,
			keyEntryAccess,
			AccessRead,
		)
	}

	if e.AllowReviewUnitApplies && (!e.Secret || e.Access != AccessWrite) {
		return fmt.Errorf(
			"%w: %s: %s needs a secret with %s: %s",
			ErrInvalid,
			pathText(e.Path),
			keyApplies,
			keyEntryAccess,
			AccessWrite,
		)
	}

	return nil
}

// flagState is the value of one flag of one entry or login block.
type flagState struct {
	at   string
	id   string
	flag string
}

// flagChange is one flag that a change sets or clears.
type flagChange struct {
	flagState

	on bool
}

// flags returns each flag that is set in d.
func (d *Document) flags() []flagState {
	var out []flagState

	for _, l := range d.leaves {
		at := topValues + "." + l.entry.Path

		if l.entry.AllowUntrustedPreviews {
			out = append(out, flagState{at: at, id: l.entry.ID, flag: keyPreviews})
		}

		if l.entry.AllowReviewUnitApplies {
			out = append(out, flagState{at: at, id: l.entry.ID, flag: keyApplies})
		}
	}

	for _, b := range d.blocks {
		if b.entry.AllowUntrustedPreviews {
			out = append(out, flagState{at: topProviders + "." + b.entry.Path, id: b.entry.ID, flag: blockPreviews})
		}
	}

	return out
}

// toggles returns each flag that is set in only one of the two documents. It
// matches by ID. A flag of an entry with no ID counts as a change on both sides.
func toggles(before, after *Document) []flagChange {
	b, a := before.orEmpty().flags(), after.orEmpty().flags()

	var out []flagChange

	add := func(from, other []flagState, on bool) {
		for _, f := range from {
			same := func(o flagState) bool { return f.id != "" && o.id == f.id && o.flag == f.flag }
			if !slices.ContainsFunc(other, same) {
				out = append(out, flagChange{flagState: f, on: on})
			}
		}
	}

	add(b, a, false)
	add(a, b, true)

	slices.SortStableFunc(out, func(x, y flagChange) int {
		return cmp.Or(cmp.Compare(x.at, y.at), cmp.Compare(x.flag, y.flag))
	})

	return out
}

// flagChanges returns what a change from before to after changes in the flags, or
// in what a flag allows: a flag that is set or cleared, a stored secret that is new
// in an entry with a flag, and a login block with a flag whose text or whose input
// changed. Each item names the entry or the block, sorted. A nil before is an empty
// document.
func flagChanges(before, after *Document, arrived arrival, reads readsOf) []string {
	b, a := before.orEmpty(), after.orEmpty()
	found := map[string]bool{}

	for _, t := range toggles(b, a) {
		found[t.at] = true
	}

	sums, flagged := newDigests(true), map[string]bool{}
	for _, f := range a.flags() {
		flagged[f.at] = true
	}

	for _, s := range unboundSecrets(b, a, arrived) {
		if flagged[s.at] {
			found[s.at] = true
		}
	}

	for _, block := range a.blocks {
		old, ok := b.blockByID(block.entry.ID)
		if !ok || !block.entry.AllowUntrustedPreviews && !old.entry.AllowUntrustedPreviews {
			continue
		}

		paths := b.taint(reads, old.node)
		maps.Copy(paths, a.taint(reads, block.node))

		if !sameBlock(old, block) || len(changedReads(b, a, paths, sums)) > 0 {
			found[topProviders+"."+block.entry.Path] = true
		}
	}

	return slices.Sorted(maps.Keys(found))
}
