package errcode

// The codes of a refusal to release change holds.
const (
	ChangeHoldChanged = "change-hold.changed"
	ChangeHoldInUse   = "change-hold.in-use"
	ChangeHoldJobRuns = "change-hold.job-runs"
	ChangeHoldNone    = "change-hold.none"
)

func changeHoldSpecs() []Spec {
	return []Spec{
		{Code: ChangeHoldChanged, Meaning: "the jobs of the open holds differ from the request", Args: nil},
		{
			Code:    ChangeHoldInUse,
			Meaning: "another holder has a state lock or a live apply claim on the unit",
			Args:    []Arg{{Name: "holder", Kind: KindIdentifier}},
		},
		{Code: ChangeHoldJobRuns, Meaning: "a job of a change hold still runs", Args: nil},
		{Code: ChangeHoldNone, Meaning: "the unit has no remaining change hold", Args: nil},
	}
}
