//go:build !linux

package main

// dropCapabilities does nothing: the launcher runs steps on Linux only, and the
// mode run refuses to start on another system (launcher.TmpfsVolume).
func dropCapabilities() error {
	return nil
}
