//go:build !race

package tofuplan_test

// raceSlowdown is the factor of the time limit of a timing test: without the
// race detector, the limit is not scaled.
const raceSlowdown = 1
