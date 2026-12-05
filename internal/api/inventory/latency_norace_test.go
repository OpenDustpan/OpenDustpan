//go:build !race

package inventory_test

// raceDetector is false when the race detector is off.
const raceDetector = false

// latencyRuns is the number of timed calls for each variant. The p95 limit
// applies in this build, so the sample is large enough for a p95.
const latencyRuns = 20
