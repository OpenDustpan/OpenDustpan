package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/internal/store/triggerstore"
)

func TestFollowsDeliveryNamespaces(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	reader := triggers{s: s}
	fixture := storetest.DueNamespaces{
		Seed: dueFixture(t, s).Seed,
		Read: reader.dueNamespaces,
		At: func(round triggerstore.DueRound, now int64) (triggerstore.DuePage, error) {
			return dueNamespacesAt(t.Context(), s.queries, round, now)
		},
	}
	fixture.Check(t)
}
