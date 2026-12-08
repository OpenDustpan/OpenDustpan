//go:build !linux

package run_test

// nestedStep needs the child subreaper flag of Linux: it does nothing on
// another system.
func nestedStep() {}
