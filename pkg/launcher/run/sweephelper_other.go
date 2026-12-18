//go:build !linux

package run

import "os/exec"

// newHelperProc is not used on this platform: only Linux runs a separate step
// user, and only Linux has a sweep helper.
func newHelperProc(pid int, start uint64, _ *exec.Cmd) *helperProc {
	return &helperProc{PID: pid, Start: start, Wait: nil, Done: nil}
}
