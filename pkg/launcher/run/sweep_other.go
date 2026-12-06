//go:build !linux

package run

import (
	"errors"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher/procwalk"
)

// errNoProc reports a platform with no /proc sweep.
var errNoProc = errors.New("the platform has no process sweep")

// otherSys is the procSys of a platform with no child subreaper. Only
// setChildSubreaper is used: it selects the mode process-group.
type otherSys struct{}

func newOtherSys() otherSys { return otherSys{} }

func (otherSys) getpid() int                    { return 0 }
func (otherSys) kill(int, syscall.Signal) error { return errNoProc }
func (otherSys) peekZombie() (int, bool, error) { return 0, false, errNoProc }
func (otherSys) waitEnd(int) error              { return errNoProc }
func (otherSys) reap(int) error                 { return errNoProc }
func (otherSys) setChildSubreaper() error       { return errNoSubreaper }
func (otherSys) pidfdOpen(int) (procwalk.Pidfd, error) {
	return procwalk.Pidfd{Signal: nil, Close: nil}, errNoProc
}
func (otherSys) proc() procFiles { return procFiles{ReadFile: nil, ReadDir: nil, Readlink: nil} }

// defaultSweepSys returns the system calls of this platform.
func defaultSweepSys() (otherSys, error) {
	return newOtherSys(), nil
}
