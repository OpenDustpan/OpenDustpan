//go:build race

package tofuplan_test

// raceSlowdown is the factor of the time limit of a timing test: the race
// detector makes the code slower by a large factor.
const raceSlowdown = 30
