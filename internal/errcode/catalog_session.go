package errcode

// SessionReasonRequired is a rotation of the session key ring with no reason
// or with a reason longer than 500 characters.
const SessionReasonRequired = "session.reason-required"

// SessionEnded is a request whose session was valid at its start and ended
// before the last byte of its body.
const SessionEnded = "session.ended"

// sessionSpecs are the codes of a request with the session cookie that the
// session checks refuse, and of a rotation of the session key ring.
func sessionSpecs() []Spec {
	return []Spec{
		{
			Code:    SessionCSRF,
			Meaning: "the request has the session cookie and a missing or wrong CSRF header",
			Args:    nil,
		},
		{
			Code:    SessionEndedByTime,
			Meaning: "the console session ended because of its idle limit or its maximum length",
			Args:    nil,
		},
		{Code: SessionOtherSite, Meaning: "the request has the session cookie and comes from another site", Args: nil},
		{Code: SessionEnded, Meaning: "the session ended before the server read the complete request", Args: nil},
		{
			Code:    SessionReasonRequired,
			Meaning: "a rotation of the session key ring needs a reason of 1 to 500 characters",
			Args:    nil,
		},
	}
}
