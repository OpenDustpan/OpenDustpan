package errcode

// The codes of a write or release refused by a change hold.
const (
	ChangeHoldChanged = "change-hold.changed"
	ChangeHoldHeld    = "change-hold.held"
	ChangeHoldInUse   = "change-hold.in-use"
	ChangeHoldJobRuns = "change-hold.job-runs"
	ChangeHoldNone    = "change-hold.none"
)

func changeHoldSpecs() []Spec {
	return []Spec{
		{Code: ChangeHoldChanged, Meaning: "the jobs of the open holds differ from the request", Args: nil},
		{
			Code:    ChangeHoldHeld,
			Meaning: "a change hold prevents a write to the unit",
			Args:    []Arg{{Name: "namespace", Kind: KindIdentifier}, {Name: "unit", Kind: KindIdentifier}},
		},
		{
			Code:    ChangeHoldInUse,
			Meaning: "another holder has a state lock or a live apply claim on the unit",
			Args:    []Arg{{Name: "holder", Kind: KindIdentifier}},
		},
		{Code: ChangeHoldJobRuns, Meaning: "a job of a change hold still runs", Args: nil},
		{Code: ChangeHoldNone, Meaning: "the unit has no remaining change hold", Args: nil},
	}
}
