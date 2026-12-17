package errcode

const (
	// SharingRuleNotFound means the producer, consumer or rule is missing.
	SharingRuleNotFound = "output-sharing.not-found"
	// SharingRuleConflict means the rule exists or the producer has 100 rules.
	SharingRuleConflict = "output-sharing.conflict"
)

func sharingRuleSpecs() []Spec {
	return []Spec{
		{Code: SharingRuleNotFound, Meaning: "the sharing rule or an object of the rule does not exist", Args: nil},
		{Code: SharingRuleConflict, Meaning: "the sharing rule exists or the producer has 100 rules", Args: nil},
	}
}
