//go:build !linux

package main

import "log/slog"

// dropCapabilities does nothing: the launcher runs steps on Linux only, and the
// mode run refuses to start on another system (launcher.TmpfsVolume).
func dropCapabilities(*slog.Logger) error {
	return nil
}
