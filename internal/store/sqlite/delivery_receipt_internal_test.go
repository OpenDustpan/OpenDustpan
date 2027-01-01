package sqlite

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/trigger"
)

func TestDeliveryReceipt(t *testing.T) {
	t.Parallel()
	s, other := new(Store), new(Store)
	storetest.CheckDeliveryReceipt(t, func(d trigger.ClaimedDelivery) any {
		return deliveryReceipt{issuer: s, claim: d}
	}, s.checkDeliveryReceipt, other.checkDeliveryReceipt)
}

func TestDeliveryReceiptNeedsIssuer(t *testing.T) {
	t.Parallel()
	var s *Store
	storetest.CheckMissingIssuer(t, func(d trigger.ClaimedDelivery) any {
		return deliveryReceipt{issuer: nil, claim: d}
	}, s.checkDeliveryReceipt)
}

func TestDeliveryStoreWait(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	now, err := storeNow(t.Context(), s.queries)
	if err != nil {
		t.Fatal(err)
	}
	dueFixture(t, s).CheckDeliveryStoreWait(t, triggers{s: s}, func(d trigger.ClaimedDelivery) any {
		return deliveryReceipt{issuer: s, claim: d}
	}, now)
}
