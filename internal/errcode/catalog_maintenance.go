package errcode

// The codes of the area. A code is never removed and never changes its
// meaning.
const (
	// MaintenanceActiveWork means that updates, runs or jobs that change resources are active, so the installation
	// cannot enter maintenance mode.
	MaintenanceActiveWork = "maintenance.active-work"
	// MaintenanceBusy means that the writes in flight did not end within the wait of the store, so the installation
	// did not enter maintenance mode.
	MaintenanceBusy = "maintenance.busy"
	// MaintenanceHeld means that maintenance mode stays until the change of the audit chain ends.
	MaintenanceHeld = "maintenance.held"
	// MaintenanceInMaintenance means that the installation is in maintenance mode.
	MaintenanceInMaintenance = "maintenance.in-maintenance"
	// MaintenanceInvalidState means that the installation state is neither normal nor maintenance.
	MaintenanceInvalidState = "maintenance.invalid-state"
	// MaintenanceNoUncheckedRestore means that a leave names a restore, and no restore keeps maintenance mode.
	MaintenanceNoUncheckedRestore = "maintenance.no-unchecked-restore"
	// MaintenanceRestoreUnchecked means that a restore keeps maintenance mode, because its live data did not pass its
	// checks, and that the leave does not name this restore or that the restore still runs.
	MaintenanceRestoreUnchecked = "maintenance.restore-unchecked"
	// MaintenanceUnavailable means that the server cannot read the installation state.
	MaintenanceUnavailable = "maintenance.unavailable"
)

// maintenanceSpecs are the codes of the installation state.
func maintenanceSpecs() []Spec {
	return []Spec{
		{
			Code:    MaintenanceActiveWork,
			Meaning: "updates, runs or jobs that change resources are active, so the installation cannot enter maintenance mode",
			Args: []Arg{
				{Name: "workCount", Kind: KindQuantity},
				{Name: "canceledCount", Kind: KindQuantity},
			},
		},
		{
			Code: MaintenanceBusy,
			Meaning: "the writes in flight did not end within the wait of the store, " +
				"so the installation did not enter maintenance mode",
			Args: nil,
		},
		{Code: MaintenanceHeld, Meaning: "maintenance mode stays until the change of the audit chain ends", Args: nil},
		{Code: MaintenanceInMaintenance, Meaning: "the installation is in maintenance mode", Args: nil},
		{
			Code:    MaintenanceInvalidState,
			Meaning: "the installation state is neither normal nor maintenance",
			Args:    nil,
		},
		{
			Code:    MaintenanceNoUncheckedRestore,
			Meaning: "the leave names a restore, but no restore keeps maintenance mode",
			Args:    nil,
		},
		{
			Code: MaintenanceRestoreUnchecked,
			Meaning: "the live data of a restore did not pass its checks, " +
				"and the leave does not name this restore or the restore still runs",
			Args: []Arg{{Name: argRestore, Kind: KindIdentifier}},
		},
		{Code: MaintenanceUnavailable, Meaning: "the server cannot read the installation state", Args: nil},
	}
}
