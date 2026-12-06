package run

import "syscall"

// sysProcAttr returns the attributes of the process of a step: its own
// session, which makes it the leader of its own process group, and SIGKILL
// when the launcher ends. A runner step has no controlling terminal to lose.
// The kernel gives a pid to no new process while a session or a process group
// still uses it, so the pid of the leader stays unique while one member of the
// step runs.
//
// Pdeathsig follows the thread that forked the step, not the process. It
// holds while no code of the launcher calls runtime.LockOSThread: a locked
// thread that ends would send SIGKILL to the step too early.
func sysProcAttr() *syscall.SysProcAttr {
	a := new(syscall.SysProcAttr)
	a.Setsid = true
	a.Pdeathsig = syscall.SIGKILL

	return a
}
