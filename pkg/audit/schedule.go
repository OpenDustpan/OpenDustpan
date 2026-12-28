package audit

import "opendustpan.org/opendustpan/pkg/durable"

// ActionChangeScheduleInterval is the action of the entry that a store writes
// when a server start changes the stored interval of a job schedule. It is
// not an action that a grant can hold: no caller asks for it.
const ActionChangeScheduleInterval = "server:change-schedule-interval"

// ScheduleIntervalEntry answers the entry of an ensure that replaced the
// interval of a schedule: its subject is by, the instance that started, its
// object is the schedule, and its time is the clock of the store. A store
// appends it in the transaction that changes the interval.
func ScheduleIntervalEntry(ensured durable.EnsuredSchedule, by string) Entry {
	old := ensured.Replaced.String()

	return Entry{
		At:         ensured.Schedule.Now.UTC(),
		Namespace:  ServerScope,
		Subject:    by,
		IDPSubject: "",
		TokenID:    "",
		Action:     ActionChangeScheduleInterval,
		Object:     ensured.Schedule.Name,
		Version:    "",
		ValuePath:  "",
		ValueCount: nil,
		Changes: []Change{
			{Key: "interval", Old: &old, New: ensured.Schedule.Interval.String(), Layer: "", TakesEffect: ""},
		},
		SourceIP:      "",
		UserAgent:     "",
		Channel:       ChannelStartup,
		Kind:          KindChange,
		Outcome:       OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "the server that started runs this schedule with another interval",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
		label:         nil,
	}
}
