package triggerstore

// DeliveryHistory holds the columns of a pending delivery that record its
// earlier tries. The claim of a delivery does not see these columns.
type DeliveryHistory struct {
	Reason     string
	LimitName  string
	LimitValue int64
	StartedBy  string
	EndedAtMS  int64
}

// Valid reports whether a pending delivery can have this history. The values
// are the ones that a wait writes, or none before the first wait. The expiry
// statement has the same conditions, so it cannot skip a valid row.
func (h DeliveryHistory) Valid() bool {
	if h.StartedBy != "" || h.EndedAtMS != 0 {
		return false
	}

	switch h.Reason {
	case "", "internal", "unavailable":
		return h.LimitName == "" && h.LimitValue == 0
	case "job.limit":
		return (h.LimitName == "unit" || h.LimitName == "namespace") && h.LimitValue > 0
	default:
		return false
	}
}
