//go:build !linux

package run

// SweepHarness is the stub of the sweep harness: it needs the child subreaper
// flag of Linux, so a program that is not Linux ends with an error code.
func SweepHarness(string) int { return 1 }
