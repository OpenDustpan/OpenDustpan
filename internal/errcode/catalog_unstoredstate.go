package errcode

// The codes of the recovery file of a changing step.
const (
	UnstoredStateNone    = "unstored-state.none"
	UnstoredStateLate    = "unstored-state.late"
	UnstoredStateStored  = "unstored-state.stored"
	UnstoredStateNotHeld = "unstored-state.not-held"
	UnstoredStateClaimed = "unstored-state.claimed"
	UnstoredStateNotNext = "unstored-state.not-next"
)

func unstoredStateSpecs() []Spec {
	return []Spec{
		{
			Code:    UnstoredStateNone,
			Meaning: "the job has no kept recovery file for that attempt and invocation",
			Args:    nil,
		},
		{
			Code:    UnstoredStateLate,
			Meaning: "the recovery file arrived after the claim lease ended and serves only as evidence",
			Args:    nil,
		},
		{Code: UnstoredStateStored, Meaning: "a person stored the recovery file already", Args: nil},
		{Code: UnstoredStateNotHeld, Meaning: "the whole-workspace hold does not allow the recovery write", Args: nil},
		{Code: UnstoredStateClaimed, Meaning: "the job had an apply claim for a part of the state", Args: nil},
		{Code: UnstoredStateNotNext, Meaning: "the recovery file does not follow the current state version", Args: nil},
	}
}
