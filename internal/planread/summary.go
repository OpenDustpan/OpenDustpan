package planread

import (
	"cmp"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/plansummary"
)

const (
	// MaxListed is the most values that all changes of one summary list. It
	// bounds the memory of a summary.
	MaxListed = 500_000
	// maxSummaryBytes is the most bytes of all names, paths and values of one
	// summary.
	maxSummaryBytes = 64 << 20
	// maxAddress is the longest address, type or other name of a resource, in bytes.
	maxAddress = 4096
)

// Summary collects the changes of one plan under the limits of a summary.
type Summary struct {
	changes []plansummary.ResourceChange
	listed  int
	bytes   int
}

// Add adds one change with the values that Compare found.
func (s *Summary) Add(
	change plansummary.ResourceChange,
	values Values,
) error {
	for _, address := range []string{change.Address, change.MovedFrom, change.Type, change.Deposed} {
		if len(address) > maxAddress {
			return fmt.Errorf("%w: a name has more than %d bytes", plansummary.ErrPlanFormat, maxAddress)
		}
	}

	if change.Address == "" {
		return fmt.Errorf("%w: a change has no address", plansummary.ErrPlanFormat)
	}

	s.listed += len(values.List)
	s.bytes += len(change.Address) + len(change.MovedFrom) + len(change.Type)

	for i := range values.List {
		v := &values.List[i]
		s.bytes += len(v.Path) + v.Before.Len() + v.After.Len()
	}

	if s.bytes > maxSummaryBytes {
		return fmt.Errorf("%w: its summary has more than %d bytes", plansummary.ErrPlanTooLarge, maxSummaryBytes)
	}

	if len(s.changes) >= plansummary.MaxSummaryChanges || s.listed > MaxListed {
		return fmt.Errorf("%w: it has more than %d changes or %d values",
			plansummary.ErrPlanTooLarge, plansummary.MaxSummaryChanges, MaxListed)
	}

	change.Values = values.List
	change.UnknownValues = values.Unknown
	change.ValuesOmitted = values.Omitted
	s.changes = append(s.changes, change)

	return nil
}

// Changes returns the changes, the ones that need attention first. The changes
// keep the order of the plan in each of the two groups.
func (s *Summary) Changes() []plansummary.ResourceChange {
	rank := func(c *plansummary.ResourceChange) int {
		if c.NeedsAttention() {
			return 0
		}

		return 1
	}

	slices.SortStableFunc(
		s.changes,
		func(a, b plansummary.ResourceChange) int {
			return cmp.Compare(rank(&a), rank(&b))
		},
	)

	return s.changes
}
