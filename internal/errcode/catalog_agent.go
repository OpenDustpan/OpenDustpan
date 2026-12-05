package errcode

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// AgentSponsorInvalid means that the sponsor list of an agent record is
	// not 1 to 5 persons that are not disabled.
	AgentSponsorInvalid = "agent.sponsor-invalid"
	// AgentSubjectReserved means that the subject dusty is one that the
	// server reserves for the agent record of the model connect request.
	AgentSubjectReserved = "agent.subject-reserved"
)

// agentSpecs are the codes of the agent record.
func agentSpecs() []Spec {
	return []Spec{
		{
			Code:    AgentSponsorInvalid,
			Meaning: "the sponsor list of an agent record is not 1 to 5 persons that are not disabled",
			Args:    nil,
		},
		{
			Code:    AgentSubjectReserved,
			Meaning: "the subject dusty is one that the server reserves for the agent record of the model connect request",
			Args:    nil,
		},
	}
}
