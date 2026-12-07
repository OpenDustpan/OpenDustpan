package dustpan

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/source"
)

// jobRefProtected is the job.RefProtected port over the source filters of a
// namespace. It reads the filter of the namespace and calls Filter.Protects
// with the ref of the start.
type jobRefProtected struct {
	filters source.Filters
}

var _ job.RefProtected = jobRefProtected{filters: nil}

// RefProtected implements job.RefProtected. It reports whether ref is
// protected by the source filter of ns. It returns ErrInvalid for a ref that
// is not valid, and its store errors wrapped.
func (a jobRefProtected) RefProtected(ctx context.Context, ns namespace.Name, ref string) (bool, error) {
	f, err := a.filters.Filter(ctx, ns)
	if err != nil {
		return false, fmt.Errorf("source filter of %s: %w", ns, err)
	}

	return f.Protects(ref), nil
}
