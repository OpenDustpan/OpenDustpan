//go:build !linux

package launcher

import "os"

// openShared refuses each file on a platform other than Linux: the helper of
// an operation runs only in a Linux pod, and the open with no link followed
// on the last element needs openat.
func openShared(_ *os.Root, name string) (*os.File, error) {
	return nil, refuseShared(SharedNotRegular, name)
}
