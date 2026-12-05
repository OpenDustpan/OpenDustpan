//go:build race

package inventory_test

// raceDetector is true when the race detector is on. The detector makes each
// store call several times slower, so the latency target does not apply.
const raceDetector = true

// latencyRuns is the number of timed calls for each variant. The p95 limit
// does not apply in this build, so the calls check only the answers: each
// unit locks and unlocks, with and without a key. Three runs send a second
// and a third key after the first one.
const latencyRuns = 3
