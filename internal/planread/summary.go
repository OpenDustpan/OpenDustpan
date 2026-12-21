package planread

import (
	"cmp"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/changeorder"
)

const (
	// MaxListed is the most values that all changes of one summary list. It
	// bounds the memory of a summary.
	MaxListed = 500_000
	// maxAddress is the longest address of a resource, in bytes.
	maxAddress = 4096
)

// Summary collects the changes of one plan under the limits of a summary.
type Summary struct {
	changes []changeorder.ResourceChange
	listed  int
}

// Add adds one change with the values that Compare found.
func (s *Summary) Add(
	change changeorder.ResourceChange,
	values Values,
) error {
	for _, address := range []string{change.Address, change.MovedFrom} {
		if len(address) > maxAddress {
			return fmt.Errorf("%w: an address has more than %d bytes", changeorder.ErrPlanFormat, maxAddress)
		}
	}

	if change.Address == "" {
		return fmt.Errorf("%w: a change has no address", changeorder.ErrPlanFormat)
	}

	s.listed += len(values.List)

	if len(s.changes) >= changeorder.MaxSummaryChanges || s.listed > MaxListed {
		return fmt.Errorf("%w: it has more than %d changes or %d values",
			changeorder.ErrPlanTooLarge, changeorder.MaxSummaryChanges, MaxListed)
	}

	change.Values = values.List
	change.UnknownValues = values.Unknown
	change.ValuesOmitted = values.Omitted
	s.changes = append(s.changes, change)

	return nil
}

// Changes returns the changes, the ones that need attention first. The changes
// keep the order of the plan in each of the two groups.
func (s *Summary) Changes() []changeorder.ResourceChange {
	rank := func(c *changeorder.ResourceChange) int {
		if c.NeedsAttention() {
			return 0
		}

		return 1
	}

	slices.SortStableFunc(
		s.changes,
		func(a, b changeorder.ResourceChange) int {
			return cmp.Compare(rank(&a), rank(&b))
		},
	)

	return s.changes
}
