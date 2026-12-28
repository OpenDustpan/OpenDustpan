package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"

	"golang.org/x/sys/unix"

	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/runner"
)

// envRestarted is the variable that dropCapabilities sets when it starts the
// binary again. It only stops a second start: a launcher that has it and still
// holds a capability ends. It never makes a check pass.
const envRestarted = "DUSTPAN_LAUNCHER_RESTARTED"

// ownBinary names the binary that runs, also when another file replaced it at
// its path.
const ownBinary = "/proc/self/exe"

// errCapabilitiesKept reports a system that gives capabilities back at execve.
var errCapabilitiesKept = errors.New("the launcher started again with no capability, but the system gave it one")

// dropCapabilities empties the permitted, effective and inheritable sets of
// the launcher. The kernel then empties the ambient set too: it keeps only
// capabilities that are permitted and inheritable. With empty sets, it does
// nothing.
//
// The sets belong to a thread, and capset changes the calling thread only. A
// step forks from the thread that runs its goroutine, so a drop on one thread
// is not enough. So the thread that has the empty sets starts the binary again
// with execve: the kernel ends the other threads, and the process keeps the
// credentials of the calling thread, its process ID and its open descriptors.
// Each thread of the new runtime then comes from a thread with empty sets.
//
// The caller must set no_new_privs first and must not read the handoff before.
// Without no_new_privs, execve gives user 0 the capabilities of the bounding
// set again. The bounding set stays: a change of it needs CAP_SETPCAP.
func dropCapabilities(log *slog.Logger) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3, Pid: 0}

	// Version 3 of the call takes two elements for the 64 bits of each set.
	var held, empty [2]unix.CapUserData

	err := unix.Capget(&header, &held[0])
	if err != nil {
		return fmt.Errorf("read the capability sets: %w", err)
	}

	sets, err := run.ReadCapabilities()
	if err != nil {
		return fmt.Errorf("read the capability sets of the threads: %w", err)
	}

	if !holdsCapability(held, sets) {
		return nil
	}

	// A preset variable with no value also counts, so that it cannot cause an
	// endless loop of starts.
	if _, ok := os.LookupEnv(envRestarted); ok {
		return errCapabilitiesKept
	}

	if err = unix.Capset(&header, &empty[0]); err != nil {
		return fmt.Errorf("empty the capability sets: %w", err)
	}

	log.Info("the launcher has no step user: start it again with no capability")

	// A return from Exec is always an error. The launcher then ends.
	return fmt.Errorf("start the launcher again with no capability: %w",
		unix.Exec(ownBinary, os.Args, append(os.Environ(), envRestarted+"=1")))
}

// holdsCapability reports whether the launcher has a capability. held is the
// answer of capget, and sets is what /proc shows. Neither is enough alone: a
// security module such as AppArmor can hide permitted and effective
// capabilities in the answer of capget, and sets has no inheritable set.
func holdsCapability(held [2]unix.CapUserData, sets runner.CapabilitySets) bool {
	return held != [2]unix.CapUserData{} || sets.Permitted|sets.Effective|sets.Ambient != 0
}
