package principal

import (
	"strconv"

	"opendustpan.org/opendustpan/pkg/setting"
)

// SettingFullSync is the key of the installation setting that makes the
// identity provider trusted for every group and each of its removals final. The
// settings resource shows the effective value and its source.
const SettingFullSync = "principal.fullSync"

// GroupFullSyncChangeKey is the change key of an add or a removal by the
// identity provider that only full sync allows.
const GroupFullSyncChangeKey = "fullSync"

// fullSyncOn is the only text that turns full sync on.
const fullSyncOn = "true"

// FullSyncOn reports whether the stored text of SettingFullSync turns full sync
// on. It fails closed: each text other than "true" is off.
func FullSyncOn(value string) bool { return value == fullSyncOn }

// FullSyncSettingDeclarations returns the declaration of SettingFullSync, for
// the settings resource of the installation. Only the database layer holds the
// value, because a sync reads it in its write transaction. Each change, also a
// change to false, needs a fresh authentication while freshAuthEnabled is on.
func FullSyncSettingDeclarations() []setting.Declaration {
	return []setting.Declaration{{
		Key: SettingFullSync, Level: setting.LevelInstallation, Kind: setting.KindBool,
		Default: strconv.FormatBool(false), Secret: false, Database: true, StaticCredentialHost: false,
		Apply: setting.ApplyLive, Check: nil,
		ReducesSecurity: func(old, next string) bool { return old != next },
		Doc: "Whether the identity provider is trusted for every group. The default is false. With true, the " +
			"identity provider can add members to a protected group, and each removal by the identity provider is " +
			"final. A closed group stays closed. Only a site administrator can change the setting.",
		Limit: 0,
	}}
}
