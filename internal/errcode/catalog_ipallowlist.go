package errcode

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// IPAllowlistInvalidCIDR means that an IP allowlist holds an entry that is
	// not a valid CIDR range, or holds too many entries.
	IPAllowlistInvalidCIDR = "ip-allowlist.invalid-cidr"
	// IPAllowlistEmptyList means that a change would leave the IP allowlists
	// on with an installation list that is empty or does not decode.
	IPAllowlistEmptyList = "ip-allowlist.empty-list"
	// IPAllowlistCallerNotListed means that a change would leave the IP
	// allowlists on with an installation list that does not contain the address
	// of the caller.
	IPAllowlistCallerNotListed = "ip-allowlist.caller-not-listed"
)

// ipAllowlistSpecs are the codes of the IP allowlist.
func ipAllowlistSpecs() []Spec {
	return []Spec{
		{
			Code:    IPAllowlistInvalidCIDR,
			Meaning: "an IP allowlist holds an entry that is not a valid CIDR range, or too many entries",
			Args:    nil,
		},
		{
			Code: IPAllowlistEmptyList,
			Meaning: "the change would leave the IP allowlists on with an installation list that is empty " +
				"or does not decode",
			Args: nil,
		},
		{
			Code: IPAllowlistCallerNotListed,
			Meaning: "the change would leave the IP allowlists on with an installation list that does not " +
				"contain the address of the caller",
			Args: nil,
		},
	}
}
