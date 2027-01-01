package backup

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// Tables of the unit settings.
const (
	tableUnitSettings       = "unit_settings"
	tableUnitDefaults       = "unit_defaults"
	tableCollectionDefaults = "collection_defaults"
)

// portColApplyTiming is the apply timing column of the defaults tables.
const portColApplyTiming = "apply_timing"

// portColCollectionID is the column of the stable ID of a collection.
const portColCollectionID = "collection_id"

// Columns of the approved code location of a unit.
const (
	portColApprovedConnection = "approved_connection"
	portColApprovedRepository = "approved_repository"
)

// portableUnitSettingsTables is the portable description of the unit settings
// tables, in the order of Tables.
func portableUnitSettingsTables() []PortableTable {
	return []PortableTable{
		{
			Table:   tableUnitSettings,
			OrderBy: []string{portColUnitID},
			Columns: []Column{
				{Name: portColUnitID, Kind: KindText},
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColVersion, Kind: KindInteger},
				{Name: portColBody, Kind: KindText},
				{Name: portColUpdatedAtMs, Kind: KindTime},
				{Name: portColApprovedConnection, Kind: KindText},
				{Name: portColApprovedRepository, Kind: KindText},
			},
		},
		{
			Table:   tableUnitDefaults,
			OrderBy: []string{portColNamespaceID},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: "pool", Kind: KindText},
				{Name: portColApplyTiming, Kind: KindText},
				{Name: "forbid_timing_override", Kind: KindBool},
				{Name: portColVersion, Kind: KindInteger},
				{Name: portColUpdatedAtMs, Kind: KindTime},
			},
		},
		{
			Table:   tableCollectionDefaults,
			OrderBy: []string{portColCollectionID},
			Columns: []Column{
				{Name: portColCollectionID, Kind: KindText},
				{Name: portColApplyTiming, Kind: KindText},
				{Name: "forbid_timing_override", Kind: KindBool},
				{Name: portColVersion, Kind: KindInteger},
				{Name: portColUpdatedAtMs, Kind: KindTime},
			},
		},
	}
}

// checkUnitSettingsValue runs the check of the column of a unit settings table
// that has one. A column of another table has none.
func checkUnitSettingsValue(table, column string, value any) error {
	if table != tableUnitSettings && !hasUnitDefaults(table) {
		return nil
	}

	if column == portColVersion {
		return checkUnitSettingsVersion(table, value)
	}

	if hasUnitDefaults(table) {
		return checkUnitDefaultsValue(table, column, value)
	}

	switch column {
	case portColBody:
		return checkUnitSettingsBody(value)
	case portColApprovedConnection, portColApprovedRepository:
		return checkApprovedLocation(column, value)
	default:
		return nil
	}
}

// checkUnitDefaultsValue runs the check of a column of the unit defaults that has one.
func checkUnitDefaultsValue(table, column string, value any) error {
	switch {
	case table == tableUnitDefaults && column == "pool":
		return checkUnitDefaultsPool(value)
	case column == portColApplyTiming:
		return checkUnitDefaultsTiming(value)
	default:
		return nil
	}
}

// hasUnitDefaults reports whether table holds the unit defaults of a level.
func hasUnitDefaults(table string) bool {
	return table == tableUnitDefaults || table == tableCollectionDefaults
}

// checkUnitSettingsBody refuses a unit settings row whose body is not a
// document that passes the checks of the settings. It returns ErrCorrupt,
// wrapped with unitsettings.ErrInvalid. The error does not hold the body.
//
// Defense in depth: the store parses the body again at each read, and the
// write checks the settings before it stores them. This check stays so that a
// restored backup fails before it reaches the database.
func checkUnitSettingsBody(value any) error {
	body, isText := value.(string)
	if !isText {
		return fmt.Errorf("unit settings row has no body: %w: %w", unitsettings.ErrInvalid, ErrCorrupt)
	}

	if _, err := unitsettings.Parse([]byte(body)); err != nil {
		return fmt.Errorf("unit settings row has an invalid body: %w: %w", unitsettings.ErrInvalid, ErrCorrupt)
	}

	return nil
}

// checkApprovedLocation refuses a connection or a repository that settings could
// not name. It returns ErrCorrupt, wrapped with unitsettings.ErrInvalid.
//
// Defense in depth: the store checks the approved location at each read. This
// check stays so that a restored backup fails before it reaches the database.
func checkApprovedLocation(column string, value any) error {
	text, isText := value.(string)
	if !isText {
		return fmt.Errorf("unit settings row has no %s: %w: %w", column, unitsettings.ErrInvalid, ErrCorrupt)
	}

	err := unitsettings.CheckConnection(text)
	if column == portColApprovedRepository {
		err = unitsettings.LocationOf("", text).Validate()
	}

	if err != nil {
		return fmt.Errorf("unit settings row has an invalid %s: %w: %w", column, unitsettings.ErrInvalid, ErrCorrupt)
	}

	return nil
}

// checkUnitDefaultsPool refuses a unit defaults row whose pool is neither empty
// nor a runner pool ID. It returns ErrCorrupt, wrapped with
// unitsettings.ErrInvalid.
//
// Defense in depth: the store checks the pool at each read and each write.
// This check stays so that a restored backup fails before it reaches the
// database.
func checkUnitDefaultsPool(value any) error {
	pool, isText := value.(string)
	if !isText {
		return fmt.Errorf("unit defaults row has no pool: %w: %w", unitsettings.ErrInvalid, ErrCorrupt)
	}

	if err := unitsettings.CheckPool(pool); err != nil {
		return fmt.Errorf("unit defaults row has an invalid pool: %w: %w", unitsettings.ErrInvalid, ErrCorrupt)
	}

	return nil
}

// checkUnitDefaultsTiming refuses a defaults row of a namespace or of a collection whose
// apply timing is neither empty nor a known one. It returns ErrCorrupt, wrapped with
// unitsettings.ErrInvalid.
//
// Defense in depth: the staged check of the restore and the store check the timing
// too. This check stays so that a restored backup fails before it reaches the
// database.
func checkUnitDefaultsTiming(value any) error {
	timing, isText := value.(string)
	if !isText {
		return fmt.Errorf("unit defaults row has no apply timing: %w: %w", unitsettings.ErrInvalid, ErrCorrupt)
	}

	if err := unitsettings.ApplyTiming(timing).Check(); err != nil {
		return fmt.Errorf("unit defaults row has an invalid apply timing: %w: %w", unitsettings.ErrInvalid, ErrCorrupt)
	}

	return nil
}

// checkUnitSettingsVersion refuses a version below one. It returns ErrCorrupt.
func checkUnitSettingsVersion(table string, value any) error {
	version, isNumber := value.(int64)
	if !isNumber || version < 1 {
		return fmt.Errorf("%s row has a version below one: %w", table, ErrCorrupt)
	}

	return nil
}
