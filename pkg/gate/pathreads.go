package gate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
)

// pathSetRead finds the places where the text of a gate can name a path set:
// touches["<ID>"], only["<ID>"], and the forms with a dot. It can find a name in
// a comment or in a string too. checkGateReads then drops the name, because the
// policy passes without it. A name that this expression misses, for example one
// with an escape, is not in the schema, so the engine refuses the policy.
var pathSetRead = regexp.MustCompile(
	`\b(?:touches|only)(?:"\s*\])?\s*(?:\[\s*"([a-z0-9][a-z0-9-]{0,62})"\s*\]|\.\s*([a-z][a-z0-9]{0,62})\b)`,
)

// checkGateReads checks the policy p, of a gate or of an entry of an ownership
// rule, against the fact schema version,
// and returns the IDs of the path sets that p reads, in order. The store refuses
// an ID that does not resolve at the scope of the gate, in the transaction of
// the write. It returns a *CheckError for a policy that the engine refuses, and
// an error that wraps ErrLimit for a policy that names more than
// MaxPathSetsPerScope path sets.
func (s *ConfigService) checkGateReads(ctx context.Context, version SchemaVersion, p Policy) ([]ID, error) {
	named := namedPathSets(p.Condition, p.Unless)
	if len(named) > MaxPathSetsPerScope {
		return nil, fmt.Errorf(
			"%w: the condition names %d path sets, above %d",
			ErrLimit,
			len(named),
			MaxPathSetsPerScope,
		)
	}

	if err := s.checkPolicy(ctx, Schema{Version: version, PathSets: named}, p); err != nil {
		return nil, err
	}

	// A path set is read when the policy does not pass without it.
	var reads []ID

	for i, id := range named {
		others := slices.Delete(slices.Clone(named), i, i+1)

		err := s.checkPolicy(ctx, Schema{Version: version, PathSets: others}, p)
		if err == nil {
			continue
		}

		if _, refused := errors.AsType[*CheckError](err); !refused {
			return nil, err
		}

		reads = append(reads, id)
	}

	return reads, nil
}

// namedPathSets returns the IDs that pathSetRead finds in texts, in order and
// each one time.
func namedPathSets(texts ...string) []ID {
	var ids []ID

	for _, text := range texts {
		for _, m := range pathSetRead.FindAllStringSubmatch(text, -1) {
			ids = append(ids, ID(m[1]+m[2]))
		}
	}

	slices.Sort(ids)

	return slices.Compact(ids)
}
