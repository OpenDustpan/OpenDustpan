package backup

import "strconv"

// EndedNotifications counts the notifications that waited at the time of the
// backup and that a restore ended. The server does not send them again.
type EndedNotifications struct {
	// WaitingDeliveries is the count of the deliveries that waited for an
	// attempt. The restore left them skipped.
	WaitingDeliveries int64 `json:"waitingDeliveries"`
	// UnroutedNotifications is the count of the notifications that had no
	// delivery yet, because the server had not matched them with the
	// subscriptions. They get no delivery.
	UnroutedNotifications int64 `json:"unroutedNotifications"`
}

// Empty reports whether no notification waited.
func (e EndedNotifications) Empty() bool {
	return e == EndedNotifications{WaitingDeliveries: 0, UnroutedNotifications: 0}
}

// valid reports whether no count is negative.
func (e EndedNotifications) valid() bool {
	return e.WaitingDeliveries >= 0 && e.UnroutedNotifications >= 0
}

// endedNotificationsAuditObject names what restore in ended, for its audit
// entry.
func endedNotificationsAuditObject(in restoreInput, ended EndedNotifications) string {
	return "restore " + in.ID.String() + " ended the notifications that waited in backup " + in.BackupID.String() +
		": deliveries " + strconv.FormatInt(ended.WaitingDeliveries, 10) +
		", notifications with no delivery " + strconv.FormatInt(ended.UnroutedNotifications, 10)
}
