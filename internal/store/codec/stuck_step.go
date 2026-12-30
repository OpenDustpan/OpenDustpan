package codec

import (
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
)

const (
	// actionEndStuckStep is the action of an operation that the server ended
	// because one of its steps did not end.
	actionEndStuckStep = "operation:end-stuck-step"
	// serverSubject names the server in an entry that no principal caused.
	serverSubject = "@server"
)

// StuckStepEntry returns the audit entry of operation id of kind, which the
// server ended at nowMs because of stuck.
func StuckStepEntry(kind durable.Kind, id durable.ID, stuck durable.StuckStepError, nowMs int64) audit.Entry {
	change := func(key, value string) audit.Change {
		return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
	}

	return audit.Entry{
		At:         time.UnixMilli(nowMs).UTC(),
		Namespace:  audit.ServerScope,
		Subject:    serverSubject,
		IDPSubject: "",
		TokenID:    "",
		Action:     actionEndStuckStep,
		Object:     "operation " + string(id),
		Version:    "",
		ValuePath:  "",
		ValueCount: nil,
		Changes: []audit.Change{
			change("kind", string(kind)),
			change("step", stuck.Step),
			change("livingExpiries", strconv.Itoa(stuck.Expiries)),
			change("limit", strconv.Itoa(durable.StuckStepLimit)),
		},
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelStartup,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeFailure,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        stuck.Error(),
		Origin:        nil,
	}
}
