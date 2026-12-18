//go:build !linux

package run_test

// sweepHelperProgram has no report on this platform: only Linux has the sweep
// helper.
func sweepHelperProgram([]string) int { return 1 }
