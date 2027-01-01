package filesets

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/source/fileset"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Copies names other uploads of the same tar file and the manifests that
// could not be checked. An unreadable target prevents all comparisons.
type Copies struct {
	Matches    []Ref
	Unreadable []Ref
}

// RedactAndListCopies redacts one item of the authorized unit. It returns the
// stored redaction even if the subsequent scan fails. Concurrent uploads can
// change the list. Only a caller authorized for the unit may see the result.
func (v *Vault) RedactAndListCopies(
	ctx context.Context, r history.Redaction, targets []string, e audit.Entry, f namespace.Fence,
) (history.Redaction, Copies, error) {
	stored, err := v.Redact(ctx, r, targets, e, f)
	if err != nil {
		return stored, Copies{}, err
	}
	ref, err := RefOf(r.Item)
	if err != nil {
		return stored, Copies{}, err
	}
	copies, err := v.copies(ctx, ref)
	if err != nil {
		return stored, Copies{}, fmt.Errorf("list file set copies: %w", err)
	}
	return stored, copies, nil
}

func (v *Vault) copies(ctx context.Context, ref Ref) (Copies, error) {
	rec, err := v.cfg.Store.Get(ctx, ref)
	if err != nil {
		return Copies{}, err
	}
	// Defense in depth: never open a substituted target from the store.
	if rec.Ref != ref {
		return Copies{}, ErrCorrupt
	}
	target, err := v.openManifest(ctx, &rec, fileset.DefaultLimits())
	if err != nil {
		if ctx.Err() != nil {
			return Copies{}, fmt.Errorf("read target manifest: %w", ctx.Err())
		}
		return Copies{Matches: nil, Unreadable: []Ref{ref}}, nil
	}
	return v.compareManifests(ctx, ref, target)
}

func (v *Vault) compareManifests(ctx context.Context, ref Ref, target *fileset.Set) (Copies, error) {
	var result Copies
	var after string
	for {
		if err := ctx.Err(); err != nil {
			return Copies{}, fmt.Errorf("read candidate manifest: %w", err)
		}
		candidate, ok, err := v.cfg.Store.NextUnredacted(ctx, ref.Unit, after)
		if err != nil || !ok {
			return result, err
		}
		if !validCandidate(&candidate, ref, after) {
			return Copies{}, ErrCorrupt
		}
		after = candidate.Ref.Item().Item
		set, err := v.openManifest(ctx, &candidate, fileset.DefaultLimits())
		if err != nil {
			result.Unreadable = append(result.Unreadable, candidate.Ref)
		} else if set.TarSHA256() == target.TarSHA256() {
			result.Matches = append(result.Matches, candidate.Ref)
		}
	}
}

// Defense in depth: the SQL query scopes the read too. Check the unit
// before the sealer sees any record from another adapter.
func validCandidate(candidate *Record, ref Ref, after string) bool {
	return candidate.Ref.Unit == ref.Unit && candidate.Ref != ref && candidate.Ref.Item().Item > after &&
		candidate.Validate() == nil && candidate.Committed() && candidate.RedactedAt.IsZero()
}
