//go:build !linux

package procwalk

import "errors"

// errUnsupported reports a platform with no sweep helper. Only Linux has the
// step user path that starts the helper.
var errUnsupported = errors.New("the sweep helper runs on Linux only")

// RealHelperSystem returns an error: this platform has no sweep helper.
func RealHelperSystem() (HelperSystem, error) {
	return HelperSystem{}, errUnsupported
}
