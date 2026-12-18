// Package triggerlimit shares the trigger caps between the settings API and
// the transaction that saves a trigger.
package triggerlimit

import (
	"errors"
	"strconv"
)

const (
	// UnitKey names the installation limit on triggers of one unit.
	UnitKey = "triggers.maxPerUnit"
	// SourceKey names the installation limit on followers of one source.
	SourceKey = "triggers.maxFollowersPerSource"
	// UnitDefault applies when the installation has no UnitKey row.
	UnitDefault = 20
	// SourceDefault applies when the installation has no SourceKey row.
	SourceDefault = 50
)

var errInvalid = errors.New("give a positive whole number in decimal without leading zeros")

// Parse accepts a positive integer in the canonical form of a setting.
// The store checks the text again on each save, including after a restore.
func Parse(raw string) (int, error) {
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 || strconv.Itoa(n) != raw {
		return 0, errInvalid
	}
	return n, nil
}
