package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestFollowsDeliveryNamespaces(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	reader := triggers{s: s}
	fixture := storetest.DueNamespaces{
		Seed: dueFixture(t, s).Seed,
		Read: reader.dueNamespaces,
		At: func(after namespace.ID, limit int, now int64) ([]triggerstore.DueNamespace, error) {
			return dueNamespacesAt(t.Context(), s.queries, after, limit, now)
		},
	}
	fixture.Check(t)
}
