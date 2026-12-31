package server

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
)

// tagInstallation is the tag of the installation operations.
const tagInstallation = "installation"

// The descriptions of the fields of the unchecked restore. The limits are a
// promise to clients, which can refuse an answer outside them.
const (
	uncheckedIDDescription   = "The ID of the restore. It has 1 to 128 characters: letters, digits, _ . : and -."
	uncheckedCodeDescription = "The error code of the restore. It starts with a lowercase letter, " +
		"has at most 64 characters, and holds lowercase letters, digits, . and - only."
	uncheckedMessageDescription = "A fixed text of the server for a person. It has 1 to 1000 characters. " +
		"It holds no part of the stored error."
	leaveRestoreDescription = "If restore checks failed, supply the unchecked restore ID from the maintenance status. " +
		"This explicit leave is an override that acknowledges the risk and does not validate the data. " +
		"While checks run, no one can leave maintenance mode. Omit the ID for manual maintenance. " +
		"With a backup target configured, repeating a successful leave with the same ID has no effect " +
		"while the server remains in normal operation."
)

// maintenanceStateBody is the body of the answers with the installation state.
func maintenanceStateBody() apidesc.Body {
	return apidesc.Typed[maintenanceStateResponse](
		"MaintenanceState",
		apidesc.DescribeField[uncheckedRestoreJSON]("id", uncheckedIDDescription),
		apidesc.DescribeField[uncheckedRestoreJSON]("failureCode", uncheckedCodeDescription),
		apidesc.DescribeField[uncheckedRestoreJSON]("message", uncheckedMessageDescription),
	)
}

// maintenanceOperationLabels names the maintenance, upgrade check, component
// and worker routes of the installation API. The key is the pattern of the
// route.
func maintenanceOperationLabels() map[string]apidesc.Label {
	return map[string]apidesc.Label{
		apidesc.Pattern(http.MethodGet, maintenancePath): apidesc.Name("getMaintenance", tagInstallation).
			On(apidesc.KindServer).
			WithBodies(apidesc.NoBody, maintenanceStateBody()),
		apidesc.Pattern(http.MethodPost, maintenanceEnterPath): apidesc.Name("enterMaintenance", tagInstallation).
			On(apidesc.KindServer).
			WithBodies(
				apidesc.Typed[enterMaintenanceRequest]("EnterMaintenanceRequest"),
				apidesc.Typed[enterMaintenanceResponse]("EnterMaintenanceResponse"),
			),
		apidesc.Pattern(http.MethodPost, maintenanceLeavePath): apidesc.Name("leaveMaintenance", tagInstallation).
			On(apidesc.KindServer).
			WithBodies(
				apidesc.OptionalRequest[leaveMaintenanceRequest](
					"LeaveMaintenanceRequest",
					apidesc.DescribeField[leaveMaintenanceRequest]("uncheckedRestore", leaveRestoreDescription),
				),
				maintenanceStateBody(),
			),
		apidesc.Pattern(http.MethodGet, upgradeCheckPath): apidesc.Name("getUpgradeCheck", tagInstallation).
			On(apidesc.KindServer).
			WithBodies(apidesc.NoBody, apidesc.Typed[upgradeCheckResponse]("UpgradeCheck")),
		apidesc.Pattern(http.MethodGet, componentsPath): apidesc.Name("getComponents", tagInstallation).
			On(apidesc.KindServer).
			WithBodies(apidesc.NoBody, apidesc.Typed[componentsResponse]("Components")),
		apidesc.Pattern(http.MethodGet, workerPath): apidesc.Name("getWorker", tagInstallation).
			On(apidesc.KindServer).
			WithBodies(apidesc.NoBody, apidesc.Typed[workerResponse](
				"WorkerReport",
				apidesc.Named[unclaimedOperationJSON]("UnclaimedOperation"),
				apidesc.Named[dueScheduleJSON]("DueSchedule"),
			)),
	}
}
