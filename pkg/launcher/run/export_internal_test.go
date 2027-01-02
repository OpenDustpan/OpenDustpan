package run

import (
	"net"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

func protocolMode(mode string) protocol.CleanupMode { return protocol.CleanupMode(mode) }

// groupOnlySys is the procSys of a test that runs real steps in parallel in
// one process. A sweep of one run would end the steps of the other runs, so
// the test selects the mode process-group: no sweep beyond the group kill.
type groupOnlySys struct{ procSys }

func (groupOnlySys) setChildSubreaper() error { return errNoSubreaper }

// NoSweep makes the run of cfg select the cleanup mode process-group.
func NoSweep(cfg *Config) {
	sys, err := defaultSweepSys()
	if err != nil {
		panic(err)
	}

	cfg.sweepSys = groupOnlySys{procSys: sys}
}

// CleanupModeLine returns the line that the launcher writes to the log of
// each step for the cleanup mode.
func CleanupModeLine(mode string) string {
	return notePrefix + cleanupLine(protocolMode(mode)) + "\n"
}

// NoCodeLine is the line in the log of the first step of a job with no source.
const NoCodeLine = notePrefix + noCodeNote + "\n"

// SetChildExe makes the run of cfg start the step child from the program at
// path, so that a step user can run it.
func SetChildExe(cfg *Config, path string) { cfg.childExe = path }

// SetSourceLimit makes the run of cfg wait at most limit for the source.
func SetSourceLimit(cfg *Config, limit time.Duration) { cfg.sourceLimit = limit }

// SetPeerCheck makes the start self-test of cfg read the peer user with check.
func SetPeerCheck(cfg *Config, check func(*net.UnixConn) (uint32, error)) { cfg.peerCheck = check }

// PlanWord returns the index of the word plan in the arguments of tofu plan.
func PlanWord(args []string) int { return job.PlanArgument(args) }

// ReadFileSetVersion exercises the launcher before the server can dispatch these assignments.
func ReadFileSetVersion(cfg *Config) { cfg.maxAssignment = runner.FileSetAssignmentVersion }
